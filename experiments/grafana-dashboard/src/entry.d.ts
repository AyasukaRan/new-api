import type { ComponentType } from "react";

/** The package is checked separately against its pinned Grafana sources. */
export function loadNativeDashboard(): Promise<{ default: ComponentType }>;
