import {
  SceneDataTransformer,
  SceneGridItem,
  SceneQueryRunner,
  type VizPanel,
} from "@grafana/scenes";
import type { DashboardPanel, MetricTarget, PanelType } from "../dashboard-config";

export function getPanelQueryRunner(panel: VizPanel): SceneQueryRunner {
  let data = panel.state.$data;
  while (data instanceof SceneDataTransformer) data = data.state.$data;
  if (!(data instanceof SceneQueryRunner)) throw new Error("Panel requires a new-api query runner");
  return data;
}

// Persist only the retained native panel contract; never serialize live frames, credentials or scene instances.
export function vizPanelToPanel(panel: VizPanel): DashboardPanel {
  const item = panel.parent;
  if (!(item instanceof SceneGridItem)) throw new Error("Panel is not in a native grid item");
  const id = Number(panel.state.key?.replace(/^panel-/, ""));
  if (!Number.isSafeInteger(id) || id < 1) throw new Error("Invalid persistent panel ID");
  if (!["timeseries", "stat", "table", "sankey"].includes(panel.state.pluginId))
    throw new Error("Unsupported panel");
  return structuredClone({
    id,
    type: panel.state.pluginId as PanelType,
    title: panel.state.title,
    description: panel.state.description,
    subtitle: panel.state.subtitle,
    pluginVersion: panel.state.pluginVersion,
    transparent: panel.state.displayMode === "transparent",
    gridPos: {
      x: item.state.x ?? 0,
      y: item.state.y ?? 0,
      w: item.state.width ?? 12,
      h: item.state.height ?? 9,
    },
    datasource: { type: "new-api", uid: "new-api" },
    targets: getPanelQueryRunner(panel).state.queries.map(
      ({ refId, metric, filters, groupBy, hide, instant, topN }) => ({
        refId,
        metric,
        filters,
        groupBy,
        hide,
        instant,
        topN,
      }),
    ) as MetricTarget[],
    options: panel.state.options,
    fieldConfig: panel.state.fieldConfig,
  });
}
