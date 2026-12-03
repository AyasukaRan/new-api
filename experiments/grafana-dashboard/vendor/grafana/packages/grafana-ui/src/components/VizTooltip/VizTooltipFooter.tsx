import { css } from '@emotion/css';
import { type ReactNode } from 'react';

import {
  type ActionModel,
  type Field,
  type GrafanaTheme2,
  type LinkModel,
} from '@grafana/data';
import { selectors } from '@grafana/e2e-selectors';
import { Trans } from '@grafana/i18n';

import { useStyles2 } from '../../themes/ThemeContext';
import { Button } from '../Button/Button';
import { Stack } from '../Layout/Stack/Stack';
import { type AdHocFilterItem } from '../Table/TableNG/types';

/** @alpha */
export interface AdHocFilterModel extends AdHocFilterItem {
  onClick: () => void;
}

/** @alpha */
export interface FilterByGroupedLabelsModel {
  onFilterForGroupedLabels?: () => void;
  onFilterOutGroupedLabels?: () => void;
}

/** @alpha */
export interface VizTooltipFooterProps {
  /** Data links to render as clickable buttons. Defaults to an empty array. */
  dataLinks?: Array<LinkModel<Field>>;
  /** Actions to render as clickable buttons. */
  actions?: Array<ActionModel<Field>>;
  /** Ad hoc filter buttons, typically used to filter dashboards by a label/value pair. */
  adHocFilters?: AdHocFilterModel[];
  /** Controls rendering of grouped label filter buttons (filter for / filter out). */
  filterByGroupedLabels?: FilterByGroupedLabelsModel;
  /** Callback to open the annotation editor for the hovered point. */
  annotate?: () => void;
  /** Content rendered at the end of the footer. */
  additionalContent?: ReactNode;
}

const ADD_ANNOTATION_ID = 'add-annotation-button';

/** @alpha */
export const VizTooltipFooter = ({
  annotate,
  adHocFilters = [],
  filterByGroupedLabels,
  additionalContent,
}: VizTooltipFooterProps) => {
  const styles = useStyles2(getStyles);

  return (
    <div className={styles.wrapper}>
      {adHocFilters.length > 0 && (
        <div className={styles.footerSection}>
          {adHocFilters.map((item, index) => (
            <Button key={index} icon="filter" variant="secondary" size="sm" onClick={item.onClick}>
              <Trans i18nKey="grafana-ui.viz-tooltip.footer-filter-for-value">
                Filter for &apos;{{ value: item.value }}&apos;
              </Trans>
            </Button>
          ))}
        </div>
      )}

      {filterByGroupedLabels && (
        <div className={styles.footerSection}>
          <Stack direction="column" gap={0.5} width="fit-content">
            <Button
              icon="filter"
              variant="secondary"
              size="sm"
              onClick={filterByGroupedLabels.onFilterForGroupedLabels}
              data-testid={selectors.components.VizTooltipFooter.buttons.apply}
            >
              <Trans i18nKey="grafana-ui.viz-tooltip.footer-apply-series-as-filter">Filter on this value</Trans>
            </Button>
            <Button
              icon="filter"
              variant="secondary"
              size="sm"
              onClick={filterByGroupedLabels.onFilterOutGroupedLabels}
              data-testid={selectors.components.VizTooltipFooter.buttons.applyInverse}
            >
              <Trans i18nKey="grafana-ui.viz-tooltip.footer-apply-series-as-inverse-filter">
                Filter out this value
              </Trans>
            </Button>
          </Stack>
        </div>
      )}
      {annotate != null && (
        <div className={styles.footerSection}>
          <Button icon="comment-alt" variant="secondary" size="sm" id={ADD_ANNOTATION_ID} onClick={annotate}>
            <Trans i18nKey="grafana-ui.viz-tooltip.footer-add-annotation">Add annotation</Trans>
          </Button>
        </div>
      )}
      {additionalContent}
    </div>
  );
};

const getStyles = (theme: GrafanaTheme2) => ({
  wrapper: css({
    display: 'flex',
    flexDirection: 'column',
    flex: 1,
    padding: theme.spacing(0),
  }),
  footerSection: css({
    borderTop: `1px solid ${theme.colors.border.medium}`,
    padding: theme.spacing(1),
  }),
});
