// @vitest-environment jsdom
import { act, createElement, type ReactElement, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { PanelNotices } from "../adapters/panel-notices";

const state = vi.hoisted(() => ({
  data: {
    series: [] as Array<{
      meta?: { notices: Array<{ severity: "warning" | "info"; text: string }> };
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
    "aria-label": label,
  }: {
    children?: ReactNode;
    onClick?: () => void;
    "aria-label"?: string;
  }) => createElement("button", { onClick, "aria-label": label }, children),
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

it("shows native coverage notices once without an inspector and clears them when data becomes complete", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const element = document.createElement("div");
  document.body.append(element);
  const root = createRoot(element);
  const notice = {
    severity: "warning" as const,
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
});
