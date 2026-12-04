import deepEqual from "fast-deep-equal";
import { dateMath } from "@grafana/data";
import type { DashboardAnalyticsScope } from "@/features/dashboard/types";
import type { HostDashboard } from "./host-dashboard";

// Reuse the scene's selection without making the hourly reports part of its live query loop.
export function subscribeAnalyticsScope(
  model: HostDashboard,
  onChange: (scope: DashboardAnalyticsScope) => void,
) {
  let subscriptions: Array<{ unsubscribe(): void }> = [];
  let previous: DashboardAnalyticsScope | undefined;
  let previousRange: string | undefined;
  let lastEmission = 0;
  let pending: ReturnType<typeof setTimeout> | undefined;

  const publish = () => {
    const timeRange = model.state.$timeRange!;
    const range = timeRange.state;
    const timeZone = timeRange.getTimeZone();
    const now = Date.now();
    const scope: DashboardAnalyticsScope = {
      from: (
        dateMath.toDateTime(range.from, {
          now,
          timezone: timeZone,
          roundUp: false,
          fiscalYearStartMonth: range.fiscalYearStartMonth,
        }) ?? range.value.from
      ).valueOf(),
      to: (
        dateMath.toDateTime(range.to, {
          now,
          timezone: timeZone,
          roundUp: true,
          fiscalYearStartMonth: range.fiscalYearStartMonth,
        }) ?? range.value.to
      ).valueOf(),
      users: [],
      models: [],
      groups: [],
      channels: [],
      nodes: [],
      editing: model.state.editing,
    };
    for (const dimension of ["users", "models", "groups", "channels", "nodes"] as const) {
      const variable = model.state.$variables?.getByName(dimension);
      if (!variable || !("value" in variable.state)) continue;
      const raw = variable.state.value;
      if (raw === "$__all" || (Array.isArray(raw) && raw.includes("$__all"))) continue;
      const value = variable.getValue();
      const values = Array.isArray(value) ? value.map(String) : [String(value ?? "")];
      if (dimension === "channels") scope.channels = values.filter(Boolean).map(Number);
      else scope[dimension] = values.filter(Boolean);
    }
    if (deepEqual(scope, previous)) return;
    const selectedRange = JSON.stringify([range.from, range.to, timeZone]);
    const remaining = 60_000 - (Date.now() - lastEmission);
    const selectionUnchanged =
      previous &&
      previousRange === selectedRange &&
      deepEqual({ ...scope, from: 0, to: 0 }, { ...previous, from: 0, to: 0 });
    if (selectionUnchanged && remaining > 0) {
      pending ??= setTimeout(() => {
        pending = undefined;
        publish();
      }, remaining);
      return;
    }
    clearTimeout(pending);
    pending = undefined;
    previous = scope;
    previousRange = selectedRange;
    lastEmission = Date.now();
    onChange(scope);
  };
  const subscribe = () => {
    for (const subscription of subscriptions) subscription.unsubscribe();
    subscriptions = [
      model.state.$timeRange!.subscribeToState(publish),
      ...(model.state.$variables?.state.variables.map((variable) =>
        variable.subscribeToState(publish),
      ) ?? []),
    ];
    publish();
  };
  const host = model.subscribeToState((state, previousState) => {
    if (
      state.$variables !== previousState.$variables ||
      state.$timeRange !== previousState.$timeRange
    )
      subscribe();
    else publish();
  });
  subscribe();
  const refresh = setInterval(publish, 60_000);
  return () => {
    clearInterval(refresh);
    clearTimeout(pending);
    host.unsubscribe();
    for (const subscription of subscriptions) subscription.unsubscribe();
  };
}
