import type { DataQuery, FieldConfigSource } from "@grafana/data";
import i18n from "i18next";

export const channelKeyMetricNames = [
  "channel_key_tokens",
  "channel_key_official_cost",
  "channel_account_balance_decrease",
] as const;

export function isChannelKeyMetric(metric: string): boolean {
  return channelKeyMetricNames.some((value) => value === metric);
}

export const metricNames = [
  "requests",
  "errors",
  "tokens",
  "input_tokens",
  "output_tokens",
  "quota",
  "cache_read_tokens",
  "cache_creation_tokens",
  "input_tokens_mean",
  "input_tokens_p95",
  "input_tokens_p99",
  "output_tokens_mean",
  "output_tokens_p95",
  "output_tokens_p99",
  "cache_read_tokens_mean",
  "cache_read_tokens_p95",
  "cache_read_tokens_p99",
  "cache_write_tokens_mean",
  "cache_write_tokens_p95",
  "cache_write_tokens_p99",
  ...channelKeyMetricNames,
  "avg_latency_ms",
  "p95_latency_ms",
  "avg_ttft_ms",
  "avg_tps",
  "success_rate",
  "peak_concurrency",
  "active_requests",
  "rpm",
  "tpm",
  "qps",
] as const;

export type MetricName = (typeof metricNames)[number];
export const metricLabels: Record<MetricName, string> = {
  requests: "Requests",
  errors: "Errors",
  tokens: "Tokens",
  input_tokens: "Input tokens",
  output_tokens: "Output tokens",
  quota: "Billing",
  cache_read_tokens: "Cache read tokens",
  cache_creation_tokens: "Cache write tokens",
  input_tokens_mean: "Mean input tokens per request",
  input_tokens_p95: "P95 input tokens per request",
  input_tokens_p99: "P99 input tokens per request",
  output_tokens_mean: "Mean output tokens per request",
  output_tokens_p95: "P95 output tokens per request",
  output_tokens_p99: "P99 output tokens per request",
  cache_read_tokens_mean: "Mean cache read tokens per request",
  cache_read_tokens_p95: "P95 cache read tokens per request",
  cache_read_tokens_p99: "P99 cache read tokens per request",
  cache_write_tokens_mean: "Mean cache write tokens per request",
  cache_write_tokens_p95: "P95 cache write tokens per request",
  cache_write_tokens_p99: "P99 cache write tokens per request",
  channel_key_tokens: "Key Token consumption",
  channel_key_official_cost: "Key consumption at official prices",
  channel_account_balance_decrease: "Supplier balance decrease",
  avg_latency_ms: "Average latency",
  p95_latency_ms: "P95 latency",
  avg_ttft_ms: "Average TTFT",
  avg_tps: "Throughput",
  success_rate: "Success rate",
  peak_concurrency: "Peak concurrency",
  active_requests: "Active requests",
  rpm: "RPM",
  tpm: "TPM",
  qps: "QPS",
};
export type PanelType = "timeseries" | "stat" | "table";
export type Dimension = "users" | "models" | "groups" | "channels" | "nodes";
export type MetricFilters = Partial<Record<Exclude<Dimension, "channels">, string[]>> & {
  channels?: number[];
};

export interface MetricTarget extends DataQuery {
  refId: string;
  metric: MetricName;
  filters?: MetricFilters;
  groupBy?: "user" | "model" | "group" | "channel" | "node";
  hide?: boolean;
}

export interface DashboardPanel {
  id: number;
  type: PanelType;
  title: string;
  description?: string;
  subtitle?: string;
  pluginVersion?: string;
  transparent?: boolean;
  gridPos: { x: number; y: number; w: number; h: number };
  datasource: { type: "new-api"; uid: "new-api" };
  targets: MetricTarget[];
  options: Record<string, unknown>;
  fieldConfig: FieldConfigSource;
}

export interface DashboardVariable {
  name: string;
  type: "query" | "custom" | "constant" | "interval";
  label?: string;
  query: string;
  multi?: boolean;
  includeAll?: boolean;
  current?: { text: string | string[]; value: string | string[] };
  options?: Array<{ text: string; value: string; selected?: boolean }>;
}

export interface DashboardConfig {
  schemaVersion: 1;
  title: string;
  panels: DashboardPanel[];
  time: { from: string; to: string };
  refresh: string;
  templating: { list: DashboardVariable[] };
}

export interface DashboardEnvelope {
  revision: number;
  dashboard: DashboardConfig | null;
}

export function createPanel(id: number, type: PanelType, title: string): DashboardPanel {
  return {
    id,
    type,
    title,
    gridPos: { x: 0, y: 0, w: 12, h: 9 },
    datasource: { type: "new-api", uid: "new-api" },
    targets: [{ refId: "A", metric: "avg_latency_ms" }],
    options: {},
    fieldConfig: { defaults: {}, overrides: [] },
  };
}

export function createDashboard(title: string, canReadChannels = false): DashboardConfig {
  const panels: DashboardPanel[] = (["requests", "tokens", "quota"] as const).map(
    (metric, index) => ({
      ...createPanel(index + 1, "stat", i18n.t(metricLabels[metric])),
      gridPos: { x: index * 8, y: 0, w: 8, h: 4 },
      targets: [{ refId: "A", metric }],
      options: {
        reduceOptions: { calcs: ["sum"], values: false },
        graphMode: "none",
        colorMode: "value",
      },
      fieldConfig: {
        defaults: {
          color: { mode: "fixed", fixedColor: ["blue", "purple", "green"][index] },
          ...(metric === "quota" ? { decimals: 4 } : {}),
        },
        overrides: [],
      },
    }),
  );
  panels.push(
    {
      ...createPanel(4, "timeseries", i18n.t(metricLabels.requests)),
      gridPos: { x: 0, y: 4, w: 12, h: 9 },
      targets: [{ refId: "A", metric: "requests", groupBy: "model" }],
    },
    {
      ...createPanel(5, "timeseries", i18n.t("Response performance")),
      gridPos: { x: 12, y: 4, w: 12, h: 9 },
      targets: [
        { refId: "A", metric: "avg_latency_ms" },
        { refId: "B", metric: "p95_latency_ms" },
      ],
    },
    {
      ...createPanel(6, "table", i18n.t("Model usage")),
      gridPos: { x: 0, y: 13, w: 24, h: 9 },
      targets: [{ refId: "A", metric: "tokens", groupBy: "model" }],
    },
  );
  for (const [index, [kind, label]] of (
    [
      ["input", "Input tokens per request"],
      ["output", "Output tokens per request"],
      ["cache_read", "Cache read tokens per request"],
      ["cache_write", "Cache write tokens per request"],
    ] as const
  ).entries()) {
    panels.push({
      ...createPanel(index + 7, "timeseries", i18n.t(label)),
      description: i18n.t(
        "Collected completed requests per time bucket; no historical backfill. Mean uses recorded usage; P95/P99 are merged histogram estimates. Input includes cache; absent cache fields count as zero. Missing, estimated or synthetic usage, Realtime sessions and async tasks are excluded.",
      ),
      gridPos: { x: (index % 2) * 12, y: 22 + Math.floor(index / 2) * 8, w: 12, h: 8 },
      targets: [
        { refId: "A", metric: `${kind}_tokens_mean` },
        { refId: "B", metric: `${kind}_tokens_p95` },
        { refId: "C", metric: `${kind}_tokens_p99` },
      ],
      fieldConfig: { defaults: { unit: "count:tokens/request", min: 0 }, overrides: [] },
    });
  }
  if (canReadChannels) {
    const descriptions = [
      "Select one channel. Recorded input and output tokens per key in the selected time range.",
      "Select one channel. Reference consumption at official prices in RMB; not the supplier's actual charge.",
      "Select one channel. Balance decreases are measured in the original currency before conversion to RMB. Keys with matching balance histories share one inferred group; recharges and missing readings break the series.",
    ];
    for (const [index, metric] of channelKeyMetricNames.entries()) {
      panels.push({
        ...createPanel(index + 11, "timeseries", i18n.t(metricLabels[metric])),
        description: i18n.t(descriptions[index]),
        gridPos: {
          x: (index % 2) * 12,
          y: 38 + Math.floor(index / 2) * 8,
          w: index === 2 ? 24 : 12,
          h: 8,
        },
        targets: [{ refId: "A", metric }],
        options: {
          legend: { showLegend: true, displayMode: "table", placement: "bottom", calcs: ["sum"] },
        },
        fieldConfig: {
          defaults: {
            min: 0,
            custom: {
              drawStyle: "bars",
              stacking: { mode: "normal", group: "A" },
              fillOpacity: 68,
              lineWidth: 0,
              spanNulls: false,
            },
          },
          overrides: [],
        },
      });
    }
  }
  return {
    schemaVersion: 1,
    title,
    time: { from: "now-6h", to: "now" },
    refresh: "",
    templating: {
      list: [
        ["users", "User"],
        ["models", "Model"],
        ["groups", "Group"],
        ["channels", "Channel"],
        ["nodes", "Node"],
      ].map(([name, label]) => ({
        name,
        label,
        type: "query",
        query: name,
        multi: true,
        includeAll: true,
        current: { value: "$__all", text: i18n.t("All") },
      })),
    },
    panels,
  };
}
