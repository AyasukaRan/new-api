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
import { hasPermission } from "@/lib/admin-permissions";
import { ROLE } from "@/lib/roles";
import { useAuthStore } from "@/stores/auth-store";
import {
  TabId,
  type PanelDataPaneTab,
  type PanelDataTabHeaderProps,
} from "app/features/dashboard-scene/panel-edit/PanelDataPane/types";
import {
  isChannelKeyMetric,
  isMonitoringMetric,
  isNodeWideMetric,
  metricLabels,
  metricNames,
  type MetricName,
  type MetricTarget,
} from "../dashboard-config";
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
  const canReadChannels = useAuthStore((state) =>
    hasPermission(state.auth.user, "channel", "read"),
  );
  const panel = props.model.state.panelRef.resolve();
  const runner = getPanelQueryRunner(panel);
  const { queries } = runner.useState();
  const { pluginId } = panel.useState();
  const targets = queries as MetricTarget[];
  function update(next: MetricTarget[]) {
    runner.setState({ queries: next });
    runner.runQueries();
  }
  if (pluginId === "sankey") {
    return (
      <div className="native-query-tab">
        {t("Configure the flow metric and stages in the visualization options.")}
      </div>
    );
  }
  return (
    <div className="native-query-tab">
      {targets.map((query) => {
        let groupLabel = t("None");
        if (isChannelKeyMetric(query.metric)) {
          const member =
            query.metric === "channel_account_balance_decrease"
              ? t("Shared balance keys")
              : t("Key");
          groupLabel = `${t("Channel")} / ${member}`;
        }
        return (
          <div key={query.refId} className="native-query-row">
            <strong>{query.refId}</strong>
            <label>
              <span>{t("Metric")}</span>
              <NativeSelect
                value={query.metric}
                aria-label={`${query.refId} ${t("Metric")}`}
                onChange={(event) =>
                  update(
                    targets.map((item) => {
                      if (item.refId !== query.refId) return item;
                      const next = { ...item, metric: event.target.value as MetricName };
                      if (isChannelKeyMetric(next.metric)) {
                        next.groupBy = undefined;
                        if (panel.state.pluginId === "table") next.instant = true;
                      }
                      if (isNodeWideMetric(next.metric) && next.groupBy !== "node")
                        next.groupBy = undefined;
                      if (!isMonitoringMetric(next.metric) && !isChannelKeyMetric(next.metric))
                        next.instant = undefined;
                      return next;
                    }),
                  )
                }
              >
                {metricNames
                  .filter(
                    (metric) =>
                      canReadChannels || !isChannelKeyMetric(metric) || metric === query.metric,
                  )
                  .map((metric) => (
                    <NativeSelectOption
                      key={metric}
                      value={metric}
                      disabled={!canReadChannels && isChannelKeyMetric(metric)}
                    >
                      {t(metricLabels[metric])}
                    </NativeSelectOption>
                  ))}
              </NativeSelect>
            </label>
            <label>
              <span>{t("Group by")}</span>
              <NativeSelect
                value={query.groupBy ?? ""}
                disabled={isChannelKeyMetric(query.metric)}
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
                <NativeSelectOption value="">{groupLabel}</NativeSelectOption>
                {Object.entries(groupLabels)
                  .filter(([value]) => value !== "node" || canReadNodes || query.groupBy === "node")
                  .filter(
                    ([value]) =>
                      !isNodeWideMetric(query.metric) ||
                      value === "node" ||
                      query.groupBy === value,
                  )
                  .filter(
                    ([value]) =>
                      !isMonitoringMetric(query.metric) ||
                      value === "model" ||
                      value === "channel" ||
                      value === "node" ||
                      query.groupBy === value,
                  )
                  .map(([value, label]) => (
                    <NativeSelectOption
                      key={value}
                      value={value}
                      disabled={
                        (value === "node" && !canReadNodes) ||
                        (isNodeWideMetric(query.metric) && value !== "node") ||
                        (isMonitoringMetric(query.metric) &&
                          (value === "user" || value === "group"))
                      }
                    >
                      {t(label)}
                    </NativeSelectOption>
                  ))}
              </NativeSelect>
            </label>
            {(isMonitoringMetric(query.metric) || isChannelKeyMetric(query.metric)) && (
              <label>
                <span>{t("Query mode")}</span>
                <NativeSelect
                  value={query.instant ? "instant" : "range"}
                  aria-label={`${query.refId} ${t("Query mode")}`}
                  onChange={(event) =>
                    update(
                      targets.map((item) =>
                        item.refId === query.refId
                          ? { ...item, instant: event.target.value === "instant" }
                          : item,
                      ),
                    )
                  }
                >
                  <NativeSelectOption value="range">{t("Time series")}</NativeSelectOption>
                  <NativeSelectOption value="instant">{t("Summary")}</NativeSelectOption>
                </NativeSelect>
              </label>
            )}
            <Button
              variant="ghost"
              aria-label={`${t("Delete")} ${query.refId}`}
              onClick={() => update(targets.filter((item) => item.refId !== query.refId))}
            >
              {t("Delete")}
            </Button>
          </div>
        );
      })}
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
