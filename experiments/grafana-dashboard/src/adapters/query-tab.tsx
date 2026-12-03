import { getNextRefId } from "@grafana/data";
import {
  SceneObjectBase,
  type SceneComponentProps,
  type SceneObjectRef,
  type SceneObjectState,
  type VizPanel,
} from "@grafana/scenes";
import { Tab } from "@grafana/ui";
import i18n from "i18next";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { ROLE } from "@/lib/roles";
import { useAuthStore } from "@/stores/auth-store";
import {
  TabId,
  type PanelDataPaneTab,
  type PanelDataTabHeaderProps,
} from "app/features/dashboard-scene/panel-edit/PanelDataPane/types";
import { metricLabels, metricNames, type MetricName, type MetricTarget } from "../dashboard-config";
import { getPanelQueryRunner } from "./serialization";

const groupLabels = {
  user: "User",
  model: "Model",
  group: "Group",
  channel: "Channel",
  node: "Node",
};

// The native data pane hosts a new-api query editor; visualization editing stays entirely upstream.
export class PanelDataQueriesTab
  extends SceneObjectBase<SceneObjectState & { panelRef: SceneObjectRef<VizPanel> }>
  implements PanelDataPaneTab
{
  static Component = QueryTabRenderer;
  tabId = TabId.Queries;
  getTabLabel() {
    return i18n.t("Queries");
  }
  getItemsCount() {
    return getPanelQueryRunner(this.state.panelRef.resolve()).state.queries.length;
  }
  renderTab(props: PanelDataTabHeaderProps) {
    return (
      <Tab
        key={this.tabId}
        label={this.getTabLabel()}
        active={props.active}
        onChangeTab={props.onChangeTab}
      />
    );
  }
}

function QueryTabRenderer(props: SceneComponentProps<PanelDataQueriesTab>) {
  const { t } = useTranslation();
  const canReadNodes = useAuthStore((state) => (state.auth.user?.role ?? 0) >= ROLE.SUPER_ADMIN);
  const panel = props.model.state.panelRef.resolve();
  const runner = getPanelQueryRunner(panel);
  const { queries } = runner.useState();
  const targets = queries as MetricTarget[];
  function update(next: MetricTarget[]) {
    runner.setState({ queries: next });
    runner.runQueries();
  }
  return (
    <div className="native-query-tab">
      {targets.map((query) => (
        <div key={query.refId} className="native-query-row">
          <strong>{query.refId}</strong>
          <label>
            <span>{t("Metric")}</span>
            <NativeSelect
              value={query.metric}
              aria-label={`${query.refId} ${t("Metric")}`}
              onChange={(event) =>
                update(
                  targets.map((item) =>
                    item.refId === query.refId
                      ? { ...item, metric: event.target.value as MetricName }
                      : item,
                  ),
                )
              }
            >
              {metricNames.map((metric) => (
                <NativeSelectOption key={metric} value={metric}>
                  {t(metricLabels[metric])}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </label>
          <label>
            <span>{t("Group by")}</span>
            <NativeSelect
              value={query.groupBy ?? ""}
              aria-label={`${query.refId} ${t("Group by")}`}
              onChange={(event) =>
                update(
                  targets.map((item) =>
                    item.refId === query.refId
                      ? {
                          ...item,
                          groupBy: (event.target.value || undefined) as MetricTarget["groupBy"],
                        }
                      : item,
                  ),
                )
              }
            >
              <NativeSelectOption value="">{t("None")}</NativeSelectOption>
              {Object.entries(groupLabels)
                .filter(([value]) => value !== "node" || canReadNodes || query.groupBy === "node")
                .map(([value, label]) => (
                  <NativeSelectOption
                    key={value}
                    value={value}
                    disabled={value === "node" && !canReadNodes}
                  >
                    {t(label)}
                  </NativeSelectOption>
                ))}
            </NativeSelect>
          </label>
          <Button
            variant="ghost"
            aria-label={`${t("Delete")} ${query.refId}`}
            onClick={() => update(targets.filter((item) => item.refId !== query.refId))}
          >
            {t("Delete")}
          </Button>
        </div>
      ))}
      <Button
        variant="outline"
        disabled={targets.length >= 16}
        onClick={() => update([...targets, { refId: getNextRefId(targets), metric: "requests" }])}
      >
        {t("Add query")}
      </Button>
    </div>
  );
}
