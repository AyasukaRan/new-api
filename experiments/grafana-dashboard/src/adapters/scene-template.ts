import { LoadingState, VariableHide, type TimeRange, type TypedVariableModel } from "@grafana/data";
import type { TemplateSrv, VariableInterpolation } from "@grafana/runtime";
import {
  SafeSerializableSceneObject,
  sceneGraph,
  type SceneObject,
  type VariableCustomFormatterFn,
} from "@grafana/scenes";

// Legacy panel editors read this service; interpolation remains owned by native Scenes.
export class SceneTemplateService implements TemplateSrv {
  private timeRange?: TimeRange;

  constructor(private readonly scene: SceneObject) {}

  getVariables(): TypedVariableModel[] {
    return sceneGraph.getVariables(this.scene).state.variables.map((variable, index) => {
      const current = variable.getValue();
      const value = Array.isArray(current) ? current.map(String) : String(current ?? "");
      const rawText = "text" in variable.state ? variable.state.text : value;
      const text = Array.isArray(rawText) ? rawText.map(String) : String(rawText ?? value);
      const option = { value, text, selected: true };
      // The legacy API needs a read-only value snapshot, not a second editable variable model.
      return {
        type: "snapshot",
        name: variable.state.name,
        label: variable.state.label,
        id: variable.state.name,
        rootStateKey: null,
        global: false,
        hide: VariableHide.dontHide,
        skipUrlSync: true,
        index,
        state: LoadingState.Done,
        error: null,
        description: variable.state.description ?? null,
        query: "",
        current: option,
        options: [option],
      };
    });
  }

  replace: TemplateSrv["replace"] = (target, scopedVars, format, interpolations) => {
    const scoped = scopedVars?.__sceneObject;
    const context = scoped instanceof SafeSerializableSceneObject ? scoped.valueOf() : this.scene;
    const values = this.timeRange
      ? {
          __from: { value: this.timeRange.from.valueOf() },
          __to: { value: this.timeRange.to.valueOf() },
          ...scopedVars,
        }
      : scopedVars;
    return sceneGraph.interpolate(
      context,
      target,
      values,
      format as string | VariableCustomFormatterFn | undefined,
      interpolations,
    );
  };

  containsTemplate(target?: string) {
    const interpolations: VariableInterpolation[] = [];
    this.replace(target, undefined, undefined, interpolations);
    return interpolations.length > 0;
  }

  updateTimeRange(timeRange: TimeRange) {
    this.timeRange = timeRange;
  }
}
