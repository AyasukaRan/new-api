import { css } from '@emotion/css';

import { type GrafanaTheme2 } from '@grafana/data';
import { type VizPanel } from '@grafana/scenes';
import { useStyles2 } from '@grafana/ui';

interface PanelEditPanelWrapperProps {
  panel: VizPanel;
  tableView?: VizPanel;
}

export function PanelEditPanelWrapper({ panel, tableView }: PanelEditPanelWrapperProps) {
  const styles = useStyles2(getStyles);

  return (
    <div className={styles.container}>
      <div className={styles.panel}>
        {tableView ? (
          <tableView.Component model={tableView} />
        ) : (
          <panel.Component model={panel} />
        )}
      </div>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  // The classic editor's splitter pane is a flex row, so the wrapper must grow or the panel measures 0 wide.
  container: css({
    display: 'flex',
    flexDirection: 'column',
    flex: '1 1 0',
    minWidth: 0,
    gap: theme.spacing(1),
    height: '100%',
  }),
  // The banner's default margin is for the dashboard page; here it lines up with the panel.
  banner: css({
    margin: 0,
  }),
  panel: css({
    display: 'flex',
    flexDirection: 'column',
    flex: '1 1 0',
    minHeight: 0,
  }),
});
