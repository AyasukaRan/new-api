// @vitest-environment jsdom
import { act, createElement, type ReactElement, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { dateTime, FieldType, LoadingState, type PanelData } from "@grafana/data";
import { PanelDataState, PanelNotices } from "../adapters/panel-notices";

const state = vi.hoisted(() => ({
  data: {
    series: [] as Array<{
      meta?: {
        notices: Array<{ severity: "warning" | "info"; text: string }>;
      };
    }>,
    error: undefined as { message: string } | undefined,
  },
}));
vi.mock("@grafana/scenes", () => ({
  SceneObjectBase: class {
    constructor(_state: unknown) {}
  },
  sceneGraph: { getData: () => ({ useState: () => state }) },
}));
vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (text: string) => text }) }));
vi.mock("@/components/empty-state", () => ({
  EmptyState: ({ title }: { title: string }) =>
    createElement("div", { "data-testid": "empty-state" }, title),
}));
vi.mock("@grafana/i18n", () => ({ t: (_key: string, text: string) => text }));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/themes/ThemeContext", () => ({
  useStyles2: () => ({}),
}));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/components/PanelChrome/PanelContext", () => ({
  usePanelContext: () => ({}),
}));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/components/Button/Button", () => ({
  Button: ({
    children,
    onClick,
    icon,
    "aria-label": label,
  }: {
    children?: ReactNode;
    onClick?: () => void;
    icon?: string;
    "aria-label"?: string;
  }) => createElement("button", { onClick, "aria-label": label, "data-icon": icon }, children),
}));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/components/Icon/Icon", () => ({
  Icon: () => null,
}));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/components/Layout/Stack/Stack", () => ({
  Stack: ({ children }: { children: ReactNode }) => createElement("div", null, children),
}));
vi.mock("../../vendor/grafana/packages/grafana-ui/src/components/Toggletip/Toggletip", async () => {
  const { cloneElement } = await import("react");
  return {
    Toggletip: ({
      children,
      show,
      content,
      footer,
      onOpen,
    }: {
      children: ReactElement<{ onClick?: () => void }>;
      show: boolean;
      content: ReactNode;
      footer: ReactNode;
      onOpen: () => void;
    }) =>
      createElement(
        "div",
        null,
        cloneElement(children, { onClick: onOpen }),
        show ? createElement("div", { role: "status" }, content, footer) : null,
      ),
  };
});

it.each([
  ["ledger_snapshot_pending", "Billing ledger totals are being prepared."],
  ["ledger_snapshot_unavailable", "Billing ledger totals are temporarily unavailable."],
  [
    "ledger_scope_unavailable",
    "Billing ledger totals do not support the selected query mode or grouping.",
  ],
  ["monitoring_source_unavailable", "Monitoring data is temporarily unavailable."],
  ["monitoring_history_preparing", "Historical monitoring is being prepared."],
  ["dashboard_source_unavailable", "Monitoring data is temporarily unavailable."],
  ["channel_key_single_channel_required", "Select exactly one channel to view key consumption."],
  ["channel_key_scope_unsupported", "Key consumption supports only the channel filter."],
  ["channel_key_scope_limit", "Select fewer channels or a shorter time range to view key usage."],
  ["channel_key_aggregation_pending", "Key consumption is being prepared."],
  ["consumed_report_pending", "Billing reports are being prepared."],
  [
    "consumed_report_scope_unavailable",
    "These reports support all users or one user. Clear the other dashboard filters to view them.",
  ],
  ["consumed_report_unavailable", "Billing reports are temporarily unavailable."],
  ["consumed_report_cost_unrecorded", "Not recorded"],
  ["", "No data available"],
])("shows the empty panel instruction without opening a notice: %s", async (reason, text) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const element = document.createElement("div");
  document.body.append(element);
  const root = createRoot(element);
  const data: PanelData = {
    state: LoadingState.Done,
    timeRange: { from: dateTime(0), to: dateTime(1), raw: { from: dateTime(0), to: dateTime(1) } },
    series: [
      {
        length: 0,
        fields: [],
        meta: { notices: [{ severity: "info", text }], custom: { coverage: { reason } } },
      },
    ],
  };
  const children = createElement("div", { "data-testid": "native-panel" }, "Native panel");
  try {
    await act(async () => root.render(createElement(PanelDataState, { data, children })));
    expect(element.textContent).toContain(text);
    expect(element.querySelector('[data-testid="native-panel"]')).toBeNull();
    data.series[0].fields = [{ name: "tokens", type: FieldType.number, config: {}, values: [0] }];
    data.series[0].length = 1;
    await act(async () => root.render(createElement(PanelDataState, { data, children })));
    expect(element.querySelector('[data-testid="empty-state"]')).toBeNull();
    expect(element.textContent).toBe("Native panel");
  } finally {
    await act(async () => root.unmount());
    element.remove();
    vi.unstubAllGlobals();
  }
});

it.each<Partial<PanelData>>([
  { error: { message: "Collection failed." } },
  { errors: [{ message: "Collection failed." }] },
  { state: LoadingState.Error },
  { state: LoadingState.Loading },
  {
    series: [
      {
        length: 1,
        fields: [{ name: "invalid", type: FieldType.string, config: {}, values: ["text"] }],
      },
    ],
  },
])("preserves the native panel for errors, loading and invalid fields: %j", async (update) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const element = document.createElement("div");
  document.body.append(element);
  const root = createRoot(element);
  const data: PanelData = {
    state: LoadingState.Done,
    timeRange: { from: dateTime(0), to: dateTime(1), raw: { from: dateTime(0), to: dateTime(1) } },
    series: [{ length: 0, fields: [] }],
    ...update,
  };
  try {
    await act(async () =>
      root.render(createElement(PanelDataState, { data, children: "Native panel" })),
    );
    expect(element.textContent).toBe("Native panel");
  } finally {
    await act(async () => root.unmount());
    element.remove();
    vi.unstubAllGlobals();
  }
});

it.each(["info", "warning"] as const)(
  "shows %s coverage with the correct icon and clears it when data becomes complete",
  async (severity) => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    const element = document.createElement("div");
    document.body.append(element);
    const root = createRoot(element);
    const notice = {
      severity,
      text: "Historical user latency was not recorded.",
    };
    state.data = {
      series: [{ meta: { notices: [notice] } }, { meta: { notices: [notice] } }],
      error: { message: "Existing query error" },
    };
    const model = new PanelNotices();
    try {
      await act(async () => root.render(createElement(PanelNotices.Component, { model })));
      const trigger = element.querySelector<HTMLButtonElement>("button[aria-label=Status]");
      expect(trigger).not.toBeNull();
      expect(trigger!.getAttribute("data-icon")).toBe(
        severity === "info" ? "info-circle" : "exclamation-triangle",
      );
      await act(async () => trigger!.click());
      expect(element.querySelector("[role=status]")?.textContent).toBe(notice.text);
      expect(element.textContent).not.toContain("Inspect");
      expect(element.textContent).not.toContain("Existing query error");
      state.data = { series: [{ meta: { notices: [] } }], error: undefined };
      await act(async () => root.render(createElement(PanelNotices.Component, { model })));
      expect(element.textContent).toBe("");
      expect(element.querySelector("button")).toBeNull();
    } finally {
      await act(async () => root.unmount());
      element.remove();
      vi.unstubAllGlobals();
    }
  },
);
