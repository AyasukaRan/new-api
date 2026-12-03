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
  metricLabels,
  type Dimension,
  type MetricFilters,
  type MetricTarget,
} from "./dashboard-config";
import { SharedMetrics } from "./shared-metrics";
import { metricCoverageLabels, type MetricSeries } from "./metrics";

const dimensions: Dimension[] = ["users", "models", "groups", "channels", "nodes"];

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
                severity: "warning" as const,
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
            let displayLabels = Object.values(series.labels);
            if (isChannelKeyMetric(series.metric)) {
              displayLabels = [series.labels.key || series.labels.account].filter(Boolean);
              if (series.labels.key_identity === "unknown" || series.labels.key === "Unknown key")
                displayLabels = [i18n.t("Unknown key")];
              if (series.labels.account) displayLabels.push(i18n.t("Balance-matched group"));
            }
            return {
              name: series.metric,
              refId: series.refId,
              length: series.points.length,
              fields: [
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
                    displayNameFromDS: [i18n.t(metricLabels[series.metric]), ...displayLabels].join(
                      " · ",
                    ),
                  },
                  values: series.points.map((point) => point.value),
                },
              ],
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
