// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { dateTime } from "@grafana/data";
import {
  CustomVariable,
  EmbeddedScene,
  QueryVariable,
  SafeSerializableSceneObject,
  SceneFlexLayout,
  SceneGridItem,
  SceneTimeRange,
  SceneVariableSet,
  VizPanel,
} from "@grafana/scenes";
import { SceneTemplateService } from "../adapters/scene-template";
import { getPanelQueryRunner } from "../adapters/serialization";
import { createDashboard, createPanel } from "../dashboard-config";
import { HostDashboard } from "../host-dashboard";
import i18n from "i18next";

vi.hoisted(() => {
  // jsdom lacks viewport APIs used by Scenes at module load; no Scene or interpolation code is mocked.
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
      takeRecords() {
        return [];
      }
    },
  );
  window.matchMedia = (query: string): MediaQueryList => ({
    matches: false,
    media: query,
    onchange: null,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent: () => false,
  });
});

function scene(value = ["alice", "bob"]) {
  return new EmbeddedScene({
    body: new SceneFlexLayout({ children: [] }),
    $variables: new SceneVariableSet({
      variables: [
        new CustomVariable({
          name: "users",
          query: "alice,bob",
          value,
          text: value,
          isMulti: true,
        }),
      ],
    }),
    $timeRange: new SceneTimeRange({ from: "2026-12-01T00:00:00Z", to: "2026-12-01T01:00:00Z" }),
  });
}

describe("native editor template adapter", () => {
  it("opens a new dashboard with real usage totals, model trends and a non-overlapping editable layout", () => {
    const document = createDashboard("Dashboard");
    expect(
      document.panels.map((panel) => ({
        type: panel.type,
        metrics: panel.targets.map((target) => target.metric),
        grid: panel.gridPos,
      })),
    ).toEqual([
      { type: "stat", metrics: ["requests"], grid: { x: 0, y: 0, w: 8, h: 4 } },
      { type: "stat", metrics: ["tokens"], grid: { x: 8, y: 0, w: 8, h: 4 } },
      { type: "stat", metrics: ["quota"], grid: { x: 16, y: 0, w: 8, h: 4 } },
      { type: "timeseries", metrics: ["requests"], grid: { x: 0, y: 4, w: 12, h: 9 } },
      {
        type: "timeseries",
        metrics: ["avg_latency_ms", "p95_latency_ms"],
        grid: { x: 12, y: 4, w: 12, h: 9 },
      },
      { type: "table", metrics: ["tokens"], grid: { x: 0, y: 13, w: 24, h: 9 } },
    ]);
    for (const panel of document.panels.slice(0, 3)) {
      expect(panel.options).toMatchObject({ reduceOptions: { calcs: ["sum"], values: false } });
      expect(panel.targets[0].groupBy).toBeUndefined();
    }
    for (const panel of [document.panels[3], document.panels[5]]) {
      expect(panel.targets[0].groupBy).toBe("model");
      expect(panel.targets[0].filters).toBeUndefined();
    }
    const model = new HostDashboard(
      { revision: 0, dashboard: document },
      { save: vi.fn(), load: vi.fn() },
    );
    expect(
      model.serialize().panels.map(({ type, targets, gridPos }) => ({ type, targets, gridPos })),
    ).toEqual(document.panels.map(({ type, targets, gridPos }) => ({ type, targets, gridPos })));
  });

  it("adopts a saved Table through native migration and persists the result without migrating it twice", async () => {
    const { initializeNativeRuntime } = await import("../runtime");
    const { loadNativePanelPlugin } = await import("../adapters/plugin-loader");
    await initializeNativeRuntime();
    const plugin = await loadNativePanelPlugin("table");
    // A real older Table option schema proves field changes through VizPanel activation.
    // This is not a claim that Grafana 13.3.1 -> 13.3.2 itself introduced these changes.
    const legacy = createPanel(1, "table", "Saved table");
    legacy.pluginVersion = "12.0.0";
    legacy.options = {
      footer: { show: true, reducer: ["count"], countRows: true, enablePagination: true },
    };
    legacy.fieldConfig = {
      defaults: { unit: "short", custom: { cellOptions: { type: "auto", wrapText: true } } },
      overrides: [
        {
          matcher: { id: "byName", options: "requests" },
          properties: [
            { id: "custom.cellOptions", value: { type: "auto", wrapText: false } },
            { id: "custom.hidden", value: true },
          ],
        },
      ],
    };
    const document = createDashboard("Migration fixture");
    document.templating.list = [];
    document.panels = [legacy];
    const model = new HostDashboard(
      { revision: 1, dashboard: document },
      { save: vi.fn(), load: vi.fn() },
    );
    const item = model.state.body.state.children[0];
    if (!(item instanceof SceneGridItem) || !(item.state.body instanceof VizPanel))
      throw new Error("Expected a native VizPanel");
    const panel = item.state.body;
    // The query lifecycle is real but manual: this configuration test must not issue network requests.
    getPanelQueryRunner(panel).setState({ runQueriesMode: "manual" });
    const migrate = vi.spyOn(plugin, "onPanelMigration");
    const deactivate = panel.activate();
    let deactivateRestored: (() => void) | undefined;
    try {
      await vi.waitFor(() => expect(panel.state.pluginVersion).toBe(plugin.meta.info.version));
      expect(migrate).toHaveBeenCalledTimes(1);
      const saved = model.serialize();
      expect(saved.panels[0].options).not.toHaveProperty("footer");
      expect(saved.panels[0].options).toHaveProperty("enablePagination", true);
      expect(saved.panels[0].fieldConfig.defaults).toMatchObject({
        unit: "short",
        custom: {
          wrapText: true,
          cellOptions: { type: "auto" },
          footer: { reducers: ["countAll"] },
        },
      });
      expect(saved.panels[0].fieldConfig.defaults.custom.cellOptions).not.toHaveProperty(
        "wrapText",
      );
      expect(saved.panels[0].fieldConfig.overrides).toEqual([
        {
          matcher: { id: "byName", options: "requests" },
          properties: [
            { id: "custom.cellOptions", value: { type: "auto" } },
            { id: "custom.wrapText", value: false },
            { id: "custom.hideFrom.viz", value: true },
          ],
        },
      ]);

      const restored = new HostDashboard(
        { revision: 2, dashboard: saved },
        { save: vi.fn(), load: vi.fn() },
      );
      const restoredItem = restored.state.body.state.children[0];
      if (
        !(restoredItem instanceof SceneGridItem) ||
        !(restoredItem.state.body instanceof VizPanel)
      )
        throw new Error("Expected a restored native VizPanel");
      const restoredPanel = restoredItem.state.body;
      getPanelQueryRunner(restoredPanel).setState({ runQueriesMode: "manual" });
      deactivateRestored = restoredPanel.activate();
      await vi.waitFor(() => expect(restoredPanel.getPlugin()).toBe(plugin));
      expect(migrate).toHaveBeenCalledTimes(1);
      expect(restored.serialize().panels[0]).toEqual(saved.panels[0]);
    } finally {
      deactivateRestored?.();
      deactivate();
      migrate.mockRestore();
    }
  }, 30_000);

  it("refreshes historical frame labels on language changes without changing the draft or fixed time range", async () => {
    await i18n.init({
      lng: "en",
      fallbackLng: "en",
      resources: {
        en: { translation: { User: "User" } },
        fr: { translation: { User: "Utilisateur" } },
      },
    });
    const document = createDashboard("Dashboard");
    document.panels = [];
    document.time = { from: "2026-12-01T00:00:00Z", to: "2026-12-01T01:00:00Z" };
    document.templating.list = [
      {
        name: "users",
        label: "User",
        type: "custom",
        query: "alice,bob",
        multi: true,
        current: { value: ["alice"], text: ["alice"] },
      },
    ];
    const model = new HostDashboard(
      { revision: 0, dashboard: document },
      { save: vi.fn(), load: vi.fn() },
    );
    const deactivate = model.activate();
    const refresh = vi.fn();
    const subscription = model.state.$timeRange!.subscribeToState(refresh);
    try {
      model.startEditing();
      model.setState({ title: "Unsaved draft" });
      await i18n.changeLanguage("fr");
      expect(model.state.$variables!.getByName("users")!.state.label).toBe("Utilisateur");
      expect(refresh).toHaveBeenCalled();
      expect(model.serialize()).toMatchObject({
        title: "Unsaved draft",
        time: document.time,
        templating: { list: [{ current: { value: ["alice"] } }] },
      });
    } finally {
      subscription.unsubscribe();
      deactivate();
      await i18n.changeLanguage("en");
    }
  });

  it("preserves the native All selection across saving and restoring instead of freezing the current options", () => {
    const document = createDashboard("Dashboard");
    const model = new HostDashboard(
      { revision: 0, dashboard: document },
      { save: vi.fn(), load: vi.fn() },
    );
    const users = model.state.$variables!.getByName("users");
    if (!(users instanceof QueryVariable)) throw new Error("Expected a native query variable");
    users.setState({
      value: "$__all",
      text: "All",
      options: [
        { label: "Alice", value: "alice" },
        { label: "Bob", value: "bob" },
      ],
    });
    expect(users.getValue()).toEqual(["alice", "bob"]);
    const saved = model.serialize();
    expect(saved.templating.list.find((variable) => variable.name === "users")?.current).toEqual({
      value: "$__all",
      text: "All",
    });
    const restored = new HostDashboard(
      { revision: 1, dashboard: saved },
      { save: vi.fn(), load: vi.fn() },
    );
    const selection = restored.state.$variables!.getByName("users");
    if (!(selection instanceof QueryVariable))
      throw new Error("Expected a restored native query variable");
    selection.setState({
      options: [
        { label: "Alice", value: "alice" },
        { label: "New user", value: "new-user" },
      ],
    });
    expect(selection.getValue()).toEqual(["alice", "new-user"]);
    selection.setState({ value: ["alice"], text: ["Alice"] });
    expect(
      restored.serialize().templating.list.find((variable) => variable.name === "users")?.current,
    ).toEqual({ value: ["alice"], text: ["Alice"] });
  });

  it("interpolates current multi-values using native formatters and retains unknown variables", () => {
    const dashboard = scene();
    const template = new SceneTemplateService(dashboard);
    expect(template.replace("${users:csv} / $missing")).toBe("alice,bob / $missing");
    const variable = dashboard.state.$variables!.state.variables[0];
    if (!(variable instanceof CustomVariable)) throw new Error("Expected a custom variable");
    variable.setState({ value: ["bob"], text: ["bob"] });
    expect(template.replace("${users:csv}")).toBe("bob");
    const snapshot = template.getVariables()[0];
    if (snapshot.type !== "snapshot") throw new Error("Expected a legacy value snapshot");
    expect(snapshot.current).toEqual({ value: ["bob"], text: ["bob"], selected: true });
  });

  it("honors the query scene and scoped values without replacing the dashboard selection", () => {
    const template = new SceneTemplateService(scene());
    expect(
      template.replace("${users:csv}", {
        __sceneObject: new SafeSerializableSceneObject(scene(["other"])),
      }),
    ).toBe("other");
    expect(template.replace("${users:csv}", { users: { value: ["scoped"] } })).toBe("scoped");
    expect(template.replace("${users:csv}")).toBe("alice,bob");
  });

  it("recognizes native variable syntax and uses the requested legacy time range for macros", () => {
    const template = new SceneTemplateService(scene());
    expect(template.containsTemplate("plain")).toBe(false);
    expect(template.containsTemplate("${users:csv}")).toBe(true);
    expect(template.containsTemplate("$unknown")).toBe(true);
    const from = dateTime(1000),
      to = dateTime(2000);
    template.updateTimeRange({ from, to, raw: { from, to } });
    expect(template.replace("$__from / $__to")).toBe("1000 / 2000");
  });
});
