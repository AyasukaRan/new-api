import type { SceneObject, VizPanel } from "@grafana/scenes";
import type { HostDashboard } from "../host-dashboard";

// The native editor asks for Grafana's application shell here. The host owns navigation and storage.
export function getDashboardSceneFor(object: SceneObject): HostDashboard {
  let current: SceneObject | undefined = object;
  while (current) {
    if ("isNewApiDashboard" in current && current.isNewApiDashboard === true) {
      return current as HostDashboard;
    }
    current = current.parent;
  }
  throw new Error("Native editor is not attached to a new-api dashboard");
}

export function getClosestVizPanel(object: SceneObject): VizPanel | null {
  let current: SceneObject | undefined = object;
  while (current) {
    if ("getPlugin" in current && "changePluginType" in current) return current as VizPanel;
    current = current.parent;
  }
  return null;
}
