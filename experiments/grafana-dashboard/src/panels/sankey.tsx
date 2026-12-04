import {
  FieldConfigProperty,
  PanelPlugin,
  type PanelProps,
  type SelectFieldConfigSettings,
} from "@grafana/data";
import { lazy, Suspense, useContext, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import i18n from "@/i18n/config";
import { EmptyState } from "@/components/empty-state";
import { LoadingState } from "@/components/loading-state";
import type { DashboardAnalyticsScope, FlowPanelOptions } from "@/features/dashboard/types";
import { HostDashboardContext } from "../adapters/dashboard-context";
import { subscribeAnalyticsScope } from "../analytics-scope";

const FlowCharts = lazy(() =>
  import("@/features/dashboard/components/flow/flow-charts").then((module) => ({
    default: module.FlowCharts,
  })),
);

function SankeyPanel(props: PanelProps<FlowPanelOptions>) {
  const { t } = useTranslation();
  const model = useContext(HostDashboardContext);
  const [scope, setScope] = useState<DashboardAnalyticsScope>();
  useEffect(() => (model ? subscribeAnalyticsScope(model, setScope) : undefined), [model]);
  if (!model) return <EmptyState title={t("Unavailable")} />;
  if (!scope) return <LoadingState />;
  return (
    <div style={{ width: props.width, height: props.height, overflow: "auto" }}>
      <Suspense fallback={<LoadingState />}>
        <FlowCharts
          scope={scope}
          embedded
          options={props.options}
          width={props.width}
          height={props.height}
        />
      </Suspense>
    </div>
  );
}

export const createPlugin = () =>
  new PanelPlugin<FlowPanelOptions>(SankeyPanel)
    .useFieldConfig({ disableStandardOptions: Object.values(FieldConfigProperty) })
    .setPanelOptions((builder) => {
      builder
        .addSelect({
          path: "metric",
          name: i18n.t("Metric"),
          defaultValue: "quota",
          settings: {
            options: [
              { value: "quota", label: i18n.t("Quota") },
              { value: "tokens", label: i18n.t("Tokens") },
              { value: "requests", label: i18n.t("Requests") },
            ],
          },
        })
        .addMultiSelect<unknown, SelectFieldConfigSettings<string>>({
          path: "dimensions",
          name: i18n.t("Show or hide flow columns"),
          defaultValue: ["channel", "channel_key"],
          settings: {
            options: [
              { value: "user", label: i18n.t("User") },
              { value: "node", label: i18n.t("Node") },
              { value: "token", label: i18n.t("Token") },
              { value: "group", label: i18n.t("Group") },
              { value: "model", label: i18n.t("Model") },
              { value: "channel", label: i18n.t("Channel") },
              { value: "channel_key", label: i18n.t("Channel Key") },
            ],
          },
        })
        .addNumberInput({
          path: "topNodeLimit",
          name: i18n.t("Display limit"),
          defaultValue: 10,
          settings: { min: 1, max: 50, integer: true },
        })
        .addSelect({
          path: "overflowMode",
          name: i18n.t("Overflow items"),
          defaultValue: "aggregate",
          settings: {
            options: [
              { value: "aggregate", label: i18n.t("Merge into Other") },
              { value: "hide", label: i18n.t("Hide") },
            ],
          },
        });
    });

export const plugin = createPlugin();
