import type { DataQuery, FieldConfigSource } from "@grafana/data";
import i18n from "i18next";

export const metricNames = [
  "requests",
  "errors",
  "tokens",
  "input_tokens",
  "output_tokens",
  "quota",
  "cache_read_tokens",
  "cache_creation_tokens",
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

export function createDashboard(title: string): DashboardConfig {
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
