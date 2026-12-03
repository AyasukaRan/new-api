import {
  FieldType,
  LoadingState,
  type DataFrame,
  type DataQueryRequest,
  type DataQueryResponse,
} from "@grafana/data";
import { RuntimeDataSource, SafeSerializableSceneObject, sceneGraph } from "@grafana/scenes";
import { map, of, type Observable } from "rxjs";
import i18n from "i18next";
import { ROLE } from "@/lib/roles";
import { useAuthStore } from "@/stores/auth-store";
import { formatTimestamp } from "@/lib/format";
import { getMetricVariables } from "./dashboard-api";
import {
  isChannelKeyMetric,
  isNodeWideMetric,
  metricLabels,
  type Dimension,
  type MetricFilters,
  type MetricTarget,
} from "./dashboard-config";
import { SharedMetrics } from "./shared-metrics";
import { metricCoverageLabels, type MetricSeries } from "./metrics";

const dimensions: Dimension[] = ["users", "models", "groups", "channels", "nodes"];
const informationalCoverage = new Set([
  "completed_log_records_include_retry_attempts",
  "logged_duration_rounded_to_seconds",
  "observed_since_collection_started",
  "concurrency_sampled_1s",
  "reported_request_token_usage",
  "channel_key_recorded_usage",
  "channel_key_official_reference",
  "channel_account_balance_observations",
  "channel_balance_shared_inference",
  "channel_key_aggregation_pending",
  "channel_key_single_channel_required",
  "no_records",
  "prometheus_sampled",
]);

export class NewApiDataSource extends RuntimeDataSource {
  private transport = new SharedMetrics();
  constructor() {
    super("new-api", "new-api");
    this.interval = "1s";
  }

  metricFindQuery(query: unknown) {
    if (typeof query !== "string" || !dimensions.includes(query as Dimension))
      return Promise.reject(new Error("Unsupported variable dimension"));
    return getMetricVariables(query as Dimension);
  }

  query(request: DataQueryRequest<MetricTarget>): Observable<DataQueryResponse> {
    if (
      (useAuthStore.getState().auth.user?.role ?? 0) < ROLE.SUPER_ADMIN &&
      request.targets.some(
        (target) => !target.hide && (target.groupBy === "node" || target.filters?.nodes?.length),
      )
    ) {
      return of({
        data: [],
        error: { message: "You do not have permission to perform this action." },
        state: LoadingState.Error,
      });
    }
    const context = request.scopedVars.__sceneObject;
    const scene = context instanceof SafeSerializableSceneObject ? context.valueOf() : undefined;
    const global: MetricFilters = {};
    for (const dimension of dimensions) {
      const variable = scene && sceneGraph.getVariables(scene).getByName(dimension);
      if (
        !variable ||
        !("value" in variable.state) ||
        variable.state.value === "$__all" ||
        (Array.isArray(variable.state.value) && variable.state.value.includes("$__all"))
      )
        continue;
      const selected = variable.getValue();
      const values = Array.isArray(selected) ? selected.map(String) : [String(selected)];
      if (dimension === "channels") global.channels = values.map(Number);
      else global[dimension] = values;
    }
    const queries = request.targets
      .filter((target) => !target.hide)
      .map((target) => {
        const filters: MetricFilters = { ...target.filters };
        let disjoint = false;
        for (const dimension of dimensions) {
          if (
            isNodeWideMetric(target.metric) &&
            (dimension === "models" || dimension === "channels")
          )
            continue;
          const selected = global[dimension];
          if (!selected?.length) continue;
          const local = filters[dimension];
          const values = local?.length
            ? selected.filter((item) =>
                local.some((candidate) => String(candidate) === String(item)),
              )
            : selected;
          if (!values.length) disjoint = true;
          if (dimension === "channels") filters.channels = values.map(Number);
          else filters[dimension] = values.map(String);
        }
        return { ...target, filters, hide: disjoint };
      })
      .filter((target) => !target.hide);
    if (!queries.length) return of({ data: [], state: LoadingState.Done });
    return this.transport
      .observe(
        {
          from: request.range.from.valueOf(),
          to: request.range.to.valueOf(),
          interval_ms: Math.max(1000, request.intervalMs),
          queries,
        },
        request.range.raw.to === "now",
      )
      .pipe(
        map((update) => {
          const error = update.error
            ? new Error(i18n.t(update.error.message), { cause: update.error })
            : undefined;
          const seriesWithCoverage: MetricSeries[] = [...(update.batch?.series ?? [])];
          for (const coverage of update.batch?.coverage ?? []) {
            if (
              coverage.reason !== "hidden_query" &&
              !seriesWithCoverage.some((series) => series.refId === coverage.refId)
            ) {
              seriesWithCoverage.push({
                refId: coverage.refId,
                metric: coverage.metric,
                labels: {},
                points: [],
              });
            }
          }
          const frames: DataFrame[] = seriesWithCoverage.map((series) => {
            const coverage = update.batch?.coverage.find((item) => item.refId === series.refId);
            const notices = [];
            if (coverage?.reason)
              notices.push({
                severity: informationalCoverage.has(coverage.reason)
                  ? ("info" as const)
                  : ("warning" as const),
                text: i18n.t(metricCoverageLabels[coverage.reason] ?? "Data is incomplete."),
              });
            if (coverage?.observed_from !== undefined && coverage.observed_until !== undefined) {
              notices.push({
                severity: "info" as const,
                text: i18n.t("Observed: {{from}} – {{to}}", {
                  from: formatTimestamp(coverage.observed_from / 1000),
                  to: formatTimestamp(coverage.observed_until / 1000),
                }),
              });
            }
            if (error) notices.push({ severity: "warning" as const, text: error.message });
            let displayLabels = Object.entries(series.labels).map(([label, value]) => {
              if (label !== "outcome") return value;
              if (value === "success") return i18n.t("Success");
              if (value === "failure") return i18n.t("Failed");
              if (value === "ignored") return i18n.t("Ignored");
              return value;
            });
            if (isChannelKeyMetric(series.metric)) {
              displayLabels = [series.labels.key || series.labels.account].filter(Boolean);
              if (series.labels.key_identity === "unknown" || series.labels.key === "Unknown key")
                displayLabels = [i18n.t("Unknown key")];
              if (series.labels.account) displayLabels.push(i18n.t("Balance-matched group"));
            }
            // Grafana's sum reducer returns zero for an all-null numeric field.
            // Keep coverage on an empty frame instead, so missing data cannot
            // become a fabricated zero or a table containing only timestamps.
            const hasValues = series.points.some((point) => point.value !== null);
            return {
              name: series.metric,
              refId: series.refId,
              length: hasValues ? series.points.length : 0,
              fields: hasValues
                ? [
                    {
                      name: "Time",
                      type: FieldType.time,
                      config: { displayNameFromDS: i18n.t("Time") },
                      values: series.points.map((point) => point.ts),
                    },
                    {
                      name: series.metric,
                      type: FieldType.number,
                      labels: series.labels,
                      config: {
                        unit: coverage?.unit === "count:tokens/request" ? "short" : coverage?.unit,
                        displayNameFromDS: [
                          i18n.t(metricLabels[series.metric]),
                          ...displayLabels,
                        ].join(" · "),
                      },
                      values: series.points.map((point) => point.value),
                    },
                  ]
                : [],
              meta: { notices, custom: { coverage } },
            };
          });
          return {
            key: "new-api-dashboard-batch",
            data: frames,
            error,
            state: error
              ? LoadingState.Error
              : update.streaming
                ? LoadingState.Streaming
                : LoadingState.Done,
          };
        }),
      );
  }
}
