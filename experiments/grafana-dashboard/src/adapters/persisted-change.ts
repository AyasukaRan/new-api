import {
  SceneGridItem,
  SceneGridLayout,
  SceneQueryRunner,
  VizPanel,
  type SceneObjectStateChangedEvent,
} from "@grafana/scenes";

// Match the retained native objects; server revisions own dashboard-level conflict handling.
export class DashboardSceneChangeTracker {
  static isUpdatingPersistedState({ payload }: SceneObjectStateChangedEvent): boolean {
    const keys = Object.keys(payload.partialUpdate);
    if (!keys.length) return false;
    if (payload.changedObject instanceof VizPanel) {
      return keys.some((key) =>
        [
          "title",
          "description",
          "subtitle",
          "pluginId",
          "options",
          "fieldConfig",
          "displayMode",
        ].includes(key),
      );
    }
    if (payload.changedObject instanceof SceneQueryRunner) {
      return keys.some((key) =>
        ["queries", "datasource", "maxDataPoints", "minInterval"].includes(key),
      );
    }
    return (
      payload.changedObject instanceof SceneGridItem ||
      payload.changedObject instanceof SceneGridLayout
    );
  }
}
