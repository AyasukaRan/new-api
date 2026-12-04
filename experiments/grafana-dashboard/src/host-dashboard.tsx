import { CoreApp, dateMath, rangeUtil } from "@grafana/data";
import { getTemplateSrv, setTemplateSrv } from "@grafana/runtime";
import {
  ConstantVariable,
  CustomVariable,
  IntervalVariable,
  QueryVariable,
  SceneDataTransformer,
  SceneGridItem,
  SceneGridLayout,
  SceneObjectBase,
  SceneQueryRunner,
  SceneTimePicker,
  SceneTimeRange,
  SceneVariableSet,
  VariableValueSelectors,
  VizPanel,
  VizPanelMenu,
  type SceneComponentProps,
  type SceneObject,
  type SceneObjectState,
} from "@grafana/scenes";
import i18n from "i18next";
import deepEqual from "fast-deep-equal";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { getServerErrorMessage, getServerErrorStatus } from "@/lib/server-error-message";
import { ROLE } from "@/lib/roles";
import { useAuthStore } from "@/stores/auth-store";
import { DashboardEditActionEvent } from "app/features/dashboard-scene/sidebar/events";
import type { PanelEditor } from "app/features/dashboard-scene/panel-edit/PanelEditor";
import {
  createPanel,
  type DashboardConfig,
  type DashboardEnvelope,
  type DashboardPanel,
  type PanelType,
} from "./dashboard-config";
import { vizPanelToPanel } from "./adapters/serialization";
import { SceneTemplateService } from "./adapters/scene-template";
import { PanelNotices } from "./adapters/panel-notices";
import { locationService } from "./adapters/location-service";

export interface DashboardPersistence {
  save(revision: number, dashboard: DashboardConfig): Promise<DashboardEnvelope>;
  load(): Promise<DashboardEnvelope>;
}

function monitoringTimeRanges() {
  return [
    { from: "now-15m", to: "now" },
    { from: "now-1h", to: "now" },
    { from: "now-6h", to: "now" },
    { from: "now-24h", to: "now" },
    { from: "now/d", to: "now" },
    { from: "now-1d/d", to: "now-1d/d" },
    { from: "now-7d", to: "now" },
    { from: "now-30d", to: "now" },
  ].map((range) => ({ ...range, display: rangeUtil.describeTimeRange(range), section: 0 }));
}

class NativeGridItem extends SceneGridItem {
  readonly isDashboardLayoutItem = true;
  setElementBody(body: VizPanel) {
    this.setState({ body });
  }
}

// Business filters are implicit query dependencies; native Scenes still owns their lifecycle.
class BusinessQueryRunner extends SceneQueryRunner {
  constructor(state: ConstructorParameters<typeof SceneQueryRunner>[0]) {
    super(state);
    this._variableDependency.getNames();
    this._variableDependency.setVariableNames(["users", "models", "groups", "channels", "nodes"]);
    this.addActivationHandler(() => {
      let panel: SceneObject | undefined = this.parent;
      while (panel && !(panel instanceof VizPanel)) panel = panel.parent;
      if (!(panel instanceof VizPanel)) return;
      const subscription = panel.subscribeToState((state, previous) => {
        if (
          state.pluginId !== previous.pluginId &&
          (state.pluginId === "sankey" || previous.pluginId === "sankey")
        ) {
          this.runQueries();
        }
      });
      return () => subscription.unsubscribe();
    });
  }
}

class DashboardControls extends SceneObjectBase<{ items: SceneObject[] } & SceneObjectState> {
  static Component = ({ model }: SceneComponentProps<DashboardControls>) => {
    const { items } = model.useState();
    return (
      <div className="native-dashboard-controls">
        {items.map((item) => (
          <item.Component key={item.state.key} model={item} />
        ))}
      </div>
    );
  };
}

class HostEditSidebar extends SceneObjectBase<
  SceneObjectState & { selected: string[]; lastEdit?: DashboardEditActionEvent }
> {
  constructor() {
    super({ selected: [] });
  }
  clearSelection() {
    this.setState({ selected: [] });
  }
  setPanelEditAction(lastEdit: DashboardEditActionEvent) {
    this.setState({ lastEdit });
  }
}

interface HostDashboardState extends SceneObjectState {
  $timeRange: SceneTimeRange;
  uid: string;
  title: string;
  body: SceneGridLayout;
  controls: DashboardControls;
  sidebar: HostEditSidebar;
  editor?: PanelEditor;
  editing: boolean;
  saving: boolean;
  hasChanges: boolean;
  conflict?: boolean;
  error?: string;
}

// Native Scenes own the grid, panels, query execution and editor state. This object supplies the new-api shell/storage contract.
export class HostDashboard extends SceneObjectBase<HostDashboardState> {
  static Component = HostDashboardRenderer;
  readonly isNewApiDashboard = true;
  private saved: DashboardEnvelope;
  private readonly persistence: DashboardPersistence;
  private scopeSearch: Record<string, string | string[]> = {};

  constructor(
    envelope: DashboardEnvelope & { dashboard: DashboardConfig },
    persistence: DashboardPersistence,
  ) {
    const document = envelope.dashboard;
    super({
      uid: "main",
      title: document.title,
      body: new SceneGridLayout({
        children: [],
        isDraggable: false,
        isResizable: false,
        isLazy: false,
      }),
      controls: new DashboardControls({
        items: [
          new VariableValueSelectors({ key: "variables" }),
          new SceneTimePicker({
            key: "time-range",
            hideTimeSettings: true,
            quickRanges: monitoringTimeRanges(),
          }),
        ],
      }),
      $timeRange: new SceneTimeRange({ from: document.time.from, to: document.time.to }),
      $variables: new SceneVariableSet({ variables: [] }),
      sidebar: new HostEditSidebar(),
      editing: false,
      saving: false,
      hasChanges: false,
    });
    this.saved = structuredClone(envelope);
    this.persistence = persistence;
    this.restore(document);
    this.addActivationHandler(() => {
      // Native locale bundles finish loading before the same scene is remounted.
      this.updateTimeRangeLabels();
      const previousTemplate = getTemplateSrv();
      const template = new SceneTemplateService(this);
      setTemplateSrv(template);
      const edits = this.subscribeToEvent(DashboardEditActionEvent, ({ payload }) =>
        payload.perform(),
      );
      const updateLanguage = () => {
        this.updateTimeRangeLabels();
        for (const variable of this.saved.dashboard!.templating.list) {
          this.state.$variables
            ?.getByName(variable.name)
            ?.setState({ label: i18n.t(variable.label ?? variable.name) });
        }
        this.state.$timeRange?.onRefresh();
      };
      i18n.on("languageChanged", updateLanguage);
      const unlisten = locationService.getHistory().listen((location) => {
        if (!new URLSearchParams(location.search).has("editPanel") && this.state.editor)
          this.setState({ editor: undefined });
      });
      return () => {
        i18n.off("languageChanged", updateLanguage);
        edits.unsubscribe();
        unlisten();
        if (getTemplateSrv() === template) setTemplateSrv(previousTemplate);
      };
    });
  }

  recordEditMutation() {
    this.setState({ hasChanges: true });
  }

  // The host router owns browser URLs. Only viewing scope enters this scene;
  // panel editor navigation remains in its isolated memory history.
  applyScopeSearch(search: Record<string, unknown> = {}) {
    const next: Record<string, string | string[]> = {};
    for (const key of [
      "from",
      "to",
      "var-users",
      "var-models",
      "var-groups",
      "var-channels",
      "var-nodes",
    ]) {
      const value = search[key];
      if (typeof value === "string" || (typeof value === "number" && Number.isFinite(value)))
        next[key] = String(value);
      else if (
        key.startsWith("var-") &&
        Array.isArray(value) &&
        value.every(
          (entry) =>
            typeof entry === "string" || (typeof entry === "number" && Number.isFinite(entry)),
        )
      )
        next[key] = value.map(String);
    }
    if (deepEqual(next, this.scopeSearch)) return;
    const changed: Record<string, string | string[]> = {};
    if (next.from !== this.scopeSearch.from || next.to !== this.scopeSearch.to) {
      const savedTime = this.saved.dashboard!.time;
      changed.from = next.from ?? savedTime.from;
      changed.to =
        next.to ?? (savedTime.from === "now/d" && savedTime.to === "now/d" ? "now" : savedTime.to);
      for (const key of ["from", "to"] as const) {
        const value = changed[key];
        if (typeof value !== "string") continue;
        if (/^-?\d+$/.test(value)) continue;
        const parsed = dateMath.toDateTime(value, {
          timezone: this.state.$timeRange?.getTimeZone(),
          roundUp: key === "to",
        });
        if (!parsed?.isValid()) delete changed[key];
        else if (!value.startsWith("now")) changed[key] = String(parsed.valueOf());
      }
    }
    for (const key of new Set([...Object.keys(next), ...Object.keys(this.scopeSearch)])) {
      if (key === "from" || key === "to") continue;
      if (deepEqual(next[key], this.scopeSearch[key])) continue;
      if (next[key] !== undefined)
        changed[key] = Array.isArray(next[key]) ? [...next[key]] : next[key];
      else {
        const variable = this.saved.dashboard!.templating.list.find(
          (entry) => `var-${entry.name}` === key,
        );
        if (variable)
          changed[key] = variable.current?.value ?? (variable.includeAll ? "$__all" : "");
      }
    }
    this.scopeSearch = next;
    this.state.$timeRange?.updateFromUrl(changed);
    for (const variable of this.state.$variables?.state.variables ?? [])
      variable.urlSync?.updateFromUrl(changed);
  }

  private updateTimeRangeLabels() {
    for (const control of this.state.controls.state.items) {
      if (control instanceof SceneTimePicker)
        control.setState({ quickRanges: monitoringTimeRanges() });
    }
  }
  getPageNav(_location?: unknown, _navIndex?: unknown) {
    return { text: this.state.title, url: locationService.getLocation().pathname };
  }
  updatePanelTitle(panel: VizPanel, title: string) {
    panel.setState({ title });
  }

  private makeGridItem(saved: DashboardPanel): NativeGridItem {
    const panel = new VizPanel({
      key: `panel-${saved.id}`,
      title: saved.title,
      description: saved.description,
      subtitle: saved.subtitle,
      pluginId: saved.type,
      pluginVersion: saved.pluginVersion,
      options: saved.options,
      fieldConfig: saved.fieldConfig,
      displayMode: saved.transparent ? "transparent" : "default",
      showMenuAlways: true,
      titleItems: [new PanelNotices()],
      $data: new SceneDataTransformer({
        transformations: [],
        $data: new BusinessQueryRunner({ datasource: saved.datasource, queries: saved.targets }),
      }),
      extendPanelContext: (_panel, context) => {
        context.app = this.state.editor ? CoreApp.PanelEditor : CoreApp.Dashboard;
      },
    });
    const menu = new VizPanelMenu({ items: [] });
    menu.addActivationHandler(() => {
      menu.setItems(
        this.state.editing
          ? [
              {
                text: i18n.t("Edit"),
                iconClassName: "edit",
                onClick: () => {
                  void this.editPanel(panel);
                },
              },
              {
                text: i18n.t("Duplicate"),
                iconClassName: "copy",
                onClick: () => this.duplicatePanel(panel),
              },
              {
                text: i18n.t("Delete"),
                iconClassName: "trash-alt",
                onClick: () => this.removePanel(panel),
              },
            ]
          : [],
      );
    });
    panel.setState({ menu });
    return new NativeGridItem({
      key: `grid-item-${saved.id}`,
      body: panel,
      x: saved.gridPos.x,
      y: saved.gridPos.y,
      width: saved.gridPos.w,
      height: saved.gridPos.h,
    });
  }

  private restore(document: DashboardConfig, preserveViewingScope = false) {
    const viewingScope = preserveViewingScope
      ? Object.assign(
          {},
          this.state.$timeRange?.getUrlState(),
          ...(this.state.$variables?.state.variables.map((variable) =>
            variable.urlSync?.getUrlState(),
          ) ?? []),
        )
      : undefined;
    this.state.body.setState({
      children: document.panels.map((panel) => this.makeGridItem(panel)),
      isDraggable: false,
      isResizable: false,
    });
    // Older dashboards saved Grafana's whole-day preset, which queries future data.
    const to =
      document.time.from === "now/d" && document.time.to === "now/d" ? "now" : document.time.to;
    if (!preserveViewingScope) this.state.$timeRange?.setState({ from: document.time.from, to });
    const variables = new SceneVariableSet({
      variables: document.templating.list
        .filter(
          (variable) =>
            variable.query !== "nodes" ||
            (useAuthStore.getState().auth.user?.role ?? 0) >= ROLE.SUPER_ADMIN,
        )
        .map((variable) => {
          const state = {
            name: variable.name,
            label: i18n.t(variable.label ?? variable.name),
            value: variable.current?.value,
            text: variable.current?.text,
            isMulti: variable.multi,
            includeAll: variable.includeAll,
          };
          if (variable.type === "query")
            return new QueryVariable({
              ...state,
              datasource: { uid: "new-api", type: "new-api" },
              query: variable.query,
            });
          if (variable.type === "constant")
            return new ConstantVariable({
              name: variable.name,
              label: variable.label,
              value: variable.current?.value ?? variable.query,
            });
          if (variable.type === "interval")
            return new IntervalVariable({
              name: variable.name,
              label: variable.label,
              intervals: variable.query.split(/[ ,]+/).filter(Boolean),
              value: String(variable.current?.value ?? ""),
            });
          return new CustomVariable({
            ...state,
            query: variable.query,
            options: variable.options?.map((option) => ({
              label: option.text,
              value: option.value,
            })),
          });
        }),
    });
    if (viewingScope) {
      for (const variable of variables.state.variables)
        variable.urlSync?.updateFromUrl(viewingScope);
    }
    this.setState({
      title: document.title,
      editor: undefined,
      editing: false,
      hasChanges: false,
      error: undefined,
      conflict: false,
      $variables: variables,
    });
  }

  serialize(): DashboardConfig {
    const document = this.saved.dashboard!;
    const range = this.state.$timeRange!.state;
    return {
      ...structuredClone(document),
      title: this.state.title,
      time: { from: range.from, to: range.to },
      panels: this.state.body.state.children.map((item) => {
        if (!(item instanceof NativeGridItem) || !(item.state.body instanceof VizPanel))
          throw new Error("Unsupported native layout item");
        return vizPanelToPanel(item.state.body);
      }),
      templating: {
        list: document.templating.list.map((variable) => {
          const current = this.state.$variables?.getByName(variable.name);
          if (!current) return variable;
          // Native getValue() expands All; persist the selection so new options stay included.
          const value =
            current instanceof CustomVariable || current instanceof QueryVariable
              ? current.state.value
              : current.getValue();
          if (
            typeof value !== "string" &&
            !(Array.isArray(value) && value.every((item) => typeof item === "string"))
          )
            return variable;
          const label =
            current instanceof CustomVariable || current instanceof QueryVariable
              ? current.state.text
              : value;
          const text = Array.isArray(label) ? label.map(String) : String(label);
          return { ...variable, current: { value, text } };
        }),
      },
    };
  }

  startEditing = () => {
    this.setState({ editing: true, error: undefined });
    this.state.body.setState({ isDraggable: true, isResizable: true });
  };

  cancel = () => {
    if (this.state.saving) return;
    this.restore(this.saved.dashboard!, true);
    locationService.partial({ editPanel: null });
  };

  save = async () => {
    if (this.state.saving) return;
    this.setState({ saving: true, error: undefined });
    try {
      const dashboard = this.serialize();
      const result = await this.persistence.save(this.saved.revision, dashboard);
      if (!result.dashboard) throw new Error("Invalid saved dashboard");
      // A late edit while the save is in flight remains a draft against the new server revision.
      const unchanged = deepEqual(this.serialize(), dashboard);
      this.saved = structuredClone(result);
      if (unchanged) {
        this.state.editor?.dashboardSaved();
        this.restore(result.dashboard);
        locationService.partial({ editPanel: null });
      } else {
        this.setState({ hasChanges: true });
      }
    } catch (error) {
      const conflict = getServerErrorStatus(error) === 409;
      this.setState({
        conflict,
        error: conflict
          ? "This dashboard changed in another session. Your edits have been kept."
          : getServerErrorMessage(error, i18n.t("Failed to save configuration")),
      });
    } finally {
      this.setState({ saving: false });
    }
  };

  reload = async () => {
    if (this.state.saving) return;
    this.setState({ saving: true, error: undefined });
    try {
      const result = await this.persistence.load();
      if (!result.dashboard) throw new Error("Failed to load");
      this.saved = structuredClone(result);
      this.restore(result.dashboard, true);
      locationService.partial({ editPanel: null });
    } catch (error) {
      this.setState({ error: getServerErrorMessage(error, i18n.t("Failed to load")) });
    } finally {
      this.setState({ saving: false });
    }
  };

  async editPanel(panel: VizPanel, isNew = false) {
    if (!this.state.editing || this.state.saving) return;
    try {
      const { buildPanelEditScene } =
        await import("app/features/dashboard-scene/panel-edit/PanelEditor");
      if (
        !this.state.body.state.children.some(
          (item) => item instanceof NativeGridItem && item.state.body === panel,
        )
      )
        return;
      const editor = buildPanelEditScene(panel, isNew);
      // Native PanelEditor expects a sidebar on the host state, without requiring Grafana's global sidebar UI.
      this.setState({ editor, error: undefined });
      locationService.partial({ editPanel: panel.state.key });
    } catch (error) {
      this.setState({ error: error instanceof Error ? error.message : "Failed to load" });
    }
  }

  private nextPanelId(): number {
    return Math.max(0, ...this.serialize().panels.map((panel) => panel.id)) + 1;
  }

  addPanel(type: PanelType) {
    if (!this.state.editing || this.state.saving) return;
    const document = createPanel(this.nextPanelId(), type, i18n.t("New panel"));
    document.gridPos.y = Math.max(
      0,
      ...this.state.body.state.children.map(
        (item) => (item.state.y ?? 0) + (item.state.height ?? 9),
      ),
    );
    const item = this.makeGridItem(document);
    this.state.body.setState({ children: [...this.state.body.state.children, item] });
    void this.editPanel(item.state.body as VizPanel, true);
  }

  duplicatePanel(panel: VizPanel) {
    if (!this.state.editing || this.state.saving) return;
    const duplicate = vizPanelToPanel(panel);
    duplicate.id = this.nextPanelId();
    duplicate.gridPos.y += duplicate.gridPos.h;
    this.state.body.setState({
      children: [...this.state.body.state.children, this.makeGridItem(duplicate)],
    });
  }

  removePanel(panel: VizPanel) {
    if (!this.state.editing || this.state.saving) return;
    this.state.body.setState({
      children: this.state.body.state.children.filter(
        (item) => !(item instanceof NativeGridItem) || item.state.body !== panel,
      ),
    });
  }
}

function HostDashboardRenderer({ model }: SceneComponentProps<HostDashboard>) {
  const { title, body, controls, editor, editing, saving, error, conflict } = model.useState();
  const { t } = useTranslation();
  const [reloadOpen, setReloadOpen] = useState(false);
  return (
    <section className="native-dashboard">
      <header className="native-dashboard-toolbar">
        <h1>{title}</h1>
        {editing ? (
          <>
            {editor ? (
              <Button
                disabled={saving}
                variant="outline"
                onClick={() => locationService.partial({ editPanel: null })}
              >
                {t("Back")}
              </Button>
            ) : (
              <Button
                disabled={saving}
                variant="outline"
                onClick={() => model.addPanel("timeseries")}
              >
                {t("Add panel")}
              </Button>
            )}
            <Button variant="outline" disabled={saving} onClick={model.cancel}>
              {t("Cancel")}
            </Button>
            <Button
              disabled={saving}
              onClick={() => {
                void model.save();
              }}
            >
              {t("Save")}
            </Button>
          </>
        ) : (
          <Button onClick={model.startEditing}>{t("Edit")}</Button>
        )}
      </header>
      {error && (
        <div role="alert">
          {t(error)}{" "}
          {conflict && (
            <Button variant="outline" disabled={saving} onClick={() => setReloadOpen(true)}>
              {t("Reload dashboard")}
            </Button>
          )}
        </div>
      )}
      <ConfirmDialog
        open={reloadOpen}
        onOpenChange={setReloadOpen}
        title={t("Discard changes")}
        desc={t("Reloading replaces your unsaved edits with the latest saved dashboard.")}
        confirmText={t("Reload dashboard")}
        handleConfirm={() => {
          setReloadOpen(false);
          void model.reload();
        }}
      />
      <div inert={saving} aria-busy={saving}>
        {editor ? (
          <div className="native-dashboard-editor">
            <editor.Component model={editor} />
          </div>
        ) : (
          <>
            <controls.Component model={controls} />
            <body.Component model={body} />
          </>
        )}
      </div>
    </section>
  );
}
