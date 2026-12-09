import {
  SceneObjectBase,
  sceneGraph,
  type SceneComponentProps,
  type SceneObjectState,
} from "@grafana/scenes";
import { LoadingState, type PanelData } from "@grafana/data";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { EmptyState } from "@/components/empty-state";
import { PanelStatus } from "../../vendor/grafana/packages/grafana-ui/src/components/PanelChrome/PanelStatus";
import type { PanelStatusItem } from "../../vendor/grafana/packages/grafana-ui/src/components/PanelChrome/types";
import { metricCoverageLabels } from "../metrics";

const emptyInstructions = new Set([
  "ledger_snapshot_pending",
  "ledger_snapshot_unavailable",
  "ledger_scope_unavailable",
  "monitoring_source_unavailable",
  "monitoring_history_preparing",
  "dashboard_source_unavailable",
  "channel_key_single_channel_required",
  "channel_key_scope_unsupported",
  "channel_key_scope_limit",
  "channel_key_aggregation_pending",
  "consumed_report_scope_unavailable",
  "consumed_report_pending",
  "consumed_report_unavailable",
  "consumed_report_limit",
  "consumed_report_finance_unavailable",
  "consumed_report_cost_unrecorded",
]);

export function PanelDataState({ data, children }: { data: PanelData; children: ReactNode }) {
  const { t } = useTranslation();
  if (
    data.error ||
    data.errors?.length ||
    (data.state !== LoadingState.Done && data.state !== LoadingState.Streaming) ||
    data.series.some((frame) => frame.length > 0 || frame.fields.length > 0)
  )
    return children;
  const reason = data.series
    .map((frame) => frame.meta?.custom?.coverage?.reason)
    .find((reason) => typeof reason === "string" && emptyInstructions.has(reason));
  return (
    <EmptyState
      title={t(reason ? metricCoverageLabels[reason] : "No data available")}
      className="min-h-0 p-3"
    />
  );
}

// Scenes gates its statusItems behind an inspector. This title item reuses the
// native notices popover without exposing an inspector that this host does not have.
export class PanelNotices extends SceneObjectBase<SceneObjectState> {
  constructor() {
    super({});
  }

  static Component = ({ model }: SceneComponentProps<PanelNotices>) => {
    const { data } = sceneGraph.getData(model).useState();
    const { t } = useTranslation();
    const items: PanelStatusItem[] = [];
    const seen = new Set<string>();
    for (const frame of data?.series ?? []) {
      for (const notice of frame.meta?.notices ?? []) {
        const severity = notice.severity ?? "info";
        const key = `${severity}:${notice.text}`;
        if (seen.has(key)) continue;
        seen.add(key);
        items.push({ severity, text: notice.text });
      }
    }
    return items.length ? <PanelStatus items={items} ariaLabel={t("Status")} /> : null;
  };
}
