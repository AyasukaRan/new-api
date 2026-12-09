import type { DashboardConfig } from "./dashboard-config";

// Read/save normalization also covers copied and imported panels. It never rewrites
// the layout or replaces a dashboard with the current default template.
export function migrateLedgerBillingTotals(dashboard: DashboardConfig): DashboardConfig {
  let changed = false;
  const panels = dashboard.panels.map((panel) => {
    if (!panel.targets.some((target) => target.metric === "monitor_billed_cny")) return panel;
    changed = true;
    const targets = panel.targets.map((target) =>
      target.metric === "monitor_billed_cny"
        ? {
            ...target,
            metric: "ledger_billed_cny" as const,
            ...(panel.type === "stat" ? { instant: true } : {}),
          }
        : target,
    );
    // A mixed stat may use its reducer for another target. A single-point ledger
    // total remains correct with that reducer, so do not change the other target.
    const billingOnly = targets.every((target) => target.metric === "ledger_billed_cny");
    const reduction = panel.options.reduceOptions;
    const previousReduction =
      reduction && typeof reduction === "object" && !Array.isArray(reduction) ? reduction : {};
    return {
      ...panel,
      targets,
      options:
        panel.type === "stat" && billingOnly
          ? {
              ...panel.options,
              reduceOptions: { ...previousReduction, calcs: ["last"], values: false },
            }
          : panel.options,
    };
  });
  return changed ? { ...dashboard, panels } : dashboard;
}
