import { memo, type MemoExoticComponent, type NamedExoticComponent } from 'react';

import { type Field, FieldType, type GrafanaTheme2, isDataFrame, isTimeSeriesFrame } from '@grafana/data';

import { TableCellDisplayMode, type TableCellOptions } from '../../types';
import {
  type TableCellRenderer,
  type TableCellRendererProps,
  type TableCellStyleOptions,
  type TableCellStyles,
} from '../types';
import { getCellOptions } from '../utils';

import { AutoCell, getStyles as getAutoCellStyles, getJsonCellStyles } from './AutoCell';
import { BarGaugeCell } from './BarGaugeCell';
import { JsonCell } from './JsonCell';
import { PillCell, getStyles as getPillStyles } from './PillCell';
import { SparklineCell, getStyles as getSparklineCellStyles } from './SparklineCell';

const wrapComponentInMemo = <P extends object>(fn: React.FunctionComponent<P>, name: string) => {
  const result = memo<P>(fn);
  result.displayName = name;
  return result;
};

export const AutoCellRenderer = wrapComponentInMemo(
  (props: TableCellRendererProps) => (
    <AutoCell
      value={props.value}
      field={props.field}
      rowIdx={props.rowIdx}
      tableRefreshEnabled={props.tableRefreshEnabled}
    />
  ),
  'AutoCellRenderer'
);

interface CellRegistryEntry {
  renderer: MemoExoticComponent<TableCellRenderer> | NamedExoticComponent<TableCellRendererProps>;
  getStyles?: TableCellStyles;
  testField?: (field: Field) => boolean;
}

const CELL_REGISTRY: Partial<Record<TableCellOptions['type'], CellRegistryEntry>> = {
  [TableCellDisplayMode.Auto]: {
    renderer: AutoCellRenderer,
    getStyles: getAutoCellStyles,
  },
  [TableCellDisplayMode.ColorBackground]: {
    renderer: AutoCellRenderer,
    getStyles: getAutoCellStyles,
  },
  [TableCellDisplayMode.ColorText]: {
    renderer: AutoCellRenderer,
    getStyles: getAutoCellStyles,
  },
  [TableCellDisplayMode.JSONView]: {
    renderer: wrapComponentInMemo(JsonCell, 'JsonCellRenderer'),
    getStyles: getJsonCellStyles,
  },
  [TableCellDisplayMode.Gauge]: {
    renderer: wrapComponentInMemo(
      (props: TableCellRendererProps) => (
        <BarGaugeCell
          field={props.field}
          value={props.value}
          theme={props.theme}
          height={props.height}
          width={props.width}
          rowIdx={props.rowIdx}
        />
      ),
      'BarGaugeCellRenderer'
    ),
  },
  [TableCellDisplayMode.Sparkline]: {
    // eslint-disable-next-line react/display-name
    renderer: wrapComponentInMemo(
      (props: TableCellRendererProps) => (
        <SparklineCell
          value={props.value}
          field={props.field}
          timeRange={props.timeRange}
          rowIdx={props.rowIdx}
          theme={props.theme}
          width={props.width}
        />
      ),
      'SparklineCellRenderer'
    ),
    getStyles: getSparklineCellStyles,
  },
  [TableCellDisplayMode.Pill]: {
    renderer: wrapComponentInMemo(
      (props: TableCellRendererProps) => (
        <PillCell
          rowIdx={props.rowIdx}
          field={props.field}
          theme={props.theme}
          getTextColorForBackground={props.getTextColorForBackground}
        />
      ),
      'PillCellRenderer'
    ),
    getStyles: getPillStyles,
    testField: (field: Field) =>
      field.type === FieldType.string ||
      (field.type === FieldType.other && field.values.some((val) => Array.isArray(val))),
  },
};

/** @internal */
export function getCellRenderer(
  field: Field,
  cellOptions: TableCellOptions = getCellOptions(field)
): TableCellRenderer {
  const cellType = cellOptions?.type ?? TableCellDisplayMode.Auto;
  if (cellType === TableCellDisplayMode.Auto) {
    return CELL_REGISTRY[getAutoRendererDisplayMode(field)]?.renderer ?? AutoCellRenderer;
  }

  // if the field fails the test for a specific renderer, fallback to Auto
  const entry = CELL_REGISTRY[cellType];
  if (entry?.testField && entry.testField(field) !== true) {
    return AutoCellRenderer;
  }

  // cautious fallback to Auto renderer in case some garbage cell type has been provided.
  return entry?.renderer ?? AutoCellRenderer;
}

/** @internal */
export function getCellSpecificStyles(
  cellType: TableCellOptions['type'],
  field: Field,
  theme: GrafanaTheme2,
  options: TableCellStyleOptions
): string | undefined {
  if (cellType === TableCellDisplayMode.Auto) {
    return getAutoRendererStyles(theme, options, field);
  }
  return CELL_REGISTRY[cellType]?.getStyles?.(theme, options);
}

/** @internal */
function getAutoRendererStyles(theme: GrafanaTheme2, options: TableCellStyleOptions, field: Field): string | undefined {
  const impliedDisplayMode = getAutoRendererDisplayMode(field);
  if (impliedDisplayMode !== TableCellDisplayMode.Auto) {
    return CELL_REGISTRY[impliedDisplayMode]?.getStyles?.(theme, options);
  }
  return getAutoCellStyles(theme, options);
}

/** @internal */
export function getAutoRendererDisplayMode(field: Field): TableCellOptions['type'] {
  if (field.type === FieldType.frame) {
    const firstValue = field.values[0];
    if (isDataFrame(firstValue) && isTimeSeriesFrame(firstValue)) {
      return TableCellDisplayMode.Sparkline;
    }
  }
  // `other` values have no scalar form, so Auto pretty-prints them as JSON.
  if (field.type === FieldType.other) {
    return TableCellDisplayMode.JSONView;
  }
  return TableCellDisplayMode.Auto;
}
