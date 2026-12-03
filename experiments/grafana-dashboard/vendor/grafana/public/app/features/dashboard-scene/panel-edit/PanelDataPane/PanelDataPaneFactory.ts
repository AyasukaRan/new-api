import { type VizPanel } from '@grafana/scenes';

import { PanelDataPane } from './PanelDataPane';
import { PanelDataQueriesTab } from './PanelDataQueriesTab';
import { type PanelDataPaneTab, TabId } from './types';

/**
 * Create a data pane for the given panel.
 * @param panel The VizPanel to create the data pane for
 * @param useQueryEditorNext Signals whether to use the query editor v2 experience or the original (v1) experience.
 */
export function createPanelDataPane(panel: VizPanel, _useQueryEditorNext: boolean | undefined) {
  const panelRef = panel.getRef();

  // The host supplies business queries; Grafana alerting and arbitrary transformations are not registered.
  const tabs: PanelDataPaneTab[] = [new PanelDataQueriesTab({ panelRef })];

  return new PanelDataPane({
    panelRef,
    tabs,
    tab: TabId.Queries,
  });
}
