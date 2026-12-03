import {
  SceneObjectBase,
  sceneGraph,
  type SceneComponentProps,
  type SceneObjectState,
} from "@grafana/scenes";
import { useTranslation } from "react-i18next";
import { PanelStatus } from "../../vendor/grafana/packages/grafana-ui/src/components/PanelChrome/PanelStatus";
import type { PanelStatusItem } from "../../vendor/grafana/packages/grafana-ui/src/components/PanelChrome/types";

// Scenes gates its statusItems behind an inspector. This title item reuses the
// native notices popover without exposing an inspector that this host does not have.
export class PanelNotices extends SceneObjectBase<SceneObjectState> {
  constructor() {
    super({});
  }

  static Component = ({ model }: SceneComponentProps<PanelNotices>) => {
    const { data } = sceneGraph.getData(model).useState();
    const { t } = useTranslation();
    const items: PanelStatusItem[] = [];
    const seen = new Set<string>();
    for (const frame of data?.series ?? []) {
      for (const notice of frame.meta?.notices ?? []) {
        const severity = notice.severity ?? "info";
        const key = `${severity}:${notice.text}`;
        if (seen.has(key)) continue;
        seen.add(key);
        items.push({ severity, text: notice.text });
      }
    }
    return items.length ? <PanelStatus items={items} ariaLabel={t("Status")} /> : null;
  };
}
