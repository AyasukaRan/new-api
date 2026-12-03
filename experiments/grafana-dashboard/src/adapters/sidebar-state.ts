import { useSessionStorage } from "react-use";

// This is editor chrome state, never a substitute for server dashboard persistence.
export function useSidebarCollapsed() {
  return useSessionStorage("new-api.grafana.options-collapsed", false);
}
