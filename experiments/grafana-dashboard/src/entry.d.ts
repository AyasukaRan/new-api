import type { ComponentType } from "react";
import type { DashboardAnalyticsScope } from "@/features/dashboard/types";

/** The package is checked separately against its pinned Grafana sources. */
export function loadNativeDashboard(): Promise<{
  default: ComponentType<{
    onScopeChange?: (scope: DashboardAnalyticsScope | undefined) => void;
    scopeSearch?: Record<string, unknown>;
  }>;
}>;
