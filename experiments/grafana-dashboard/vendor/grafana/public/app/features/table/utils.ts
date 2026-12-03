import {
  type ActionModel,
  type DataFrame,
  type Field,
  type FieldConfigSource,
  FieldMatcherID,
  type InterpolateFunction,
} from '@grafana/data';
import { type MatcherScope } from '@grafana/schema';
import { type TableSortByFieldState } from '@grafana/ui/internal';

/**
 * Returns the index of the frame to display, clamped to the range of available frames.
 */
export function getCurrentFrameIndex(frames: DataFrame[], options: { frameIndex: number }) {
  return options.frameIndex > 0 && options.frameIndex < frames.length ? options.frameIndex : 0;
}

/**
 * Persists a column width change as a `custom.width` field override, matched by field display name
 * and matcher scope. An unscoped override is treated as implicitly 'series'.
 */
export function onColumnResize(
  fieldDisplayName: string,
  width: number,
  fieldScope: MatcherScope = 'series',
  props: { fieldConfig: FieldConfigSource; onFieldConfigChange: (fieldConfig: FieldConfigSource) => void }
) {
  const { fieldConfig } = props;
  const { overrides } = fieldConfig;

  const matcherId = FieldMatcherID.byName;
  const propId = 'custom.width';

  // look for existing override. an unscoped override is treated as implicitly 'series'.
  const override = overrides.find(
    (o) =>
      o.matcher.id === matcherId &&
      o.matcher.options === fieldDisplayName &&
      (o.matcher.scope ?? 'series') === fieldScope
  );

  if (override) {
    // look for existing property
    const property = override.properties.find((prop) => prop.id === propId);
    if (property) {
      property.value = width;
    } else {
      override.properties.push({ id: propId, value: width });
    }
  } else {
    overrides.push({
      matcher: { id: matcherId, options: fieldDisplayName, scope: fieldScope },
      properties: [{ id: propId, value: width }],
    });
  }

  props.onFieldConfigChange({
    ...fieldConfig,
    overrides,
  });
}

/**
 * Persists a sort change onto the panel options. Generic over the options shape so it can be reused
 * by any panel whose options include a `sortBy` array.
 */
export function onSortByChange<TOptions extends { sortBy?: TableSortByFieldState[] }>(
  sortBy: TableSortByFieldState[],
  props: { options: TOptions; onOptionsChange: (options: TOptions) => void }
) {
  props.onOptionsChange({
    ...props.options,
    sortBy,
  });
}

/**
 * Network actions are not part of the embedded host's panel capabilities.
 */
export const getCellActions = (
  _dataFrame: DataFrame,
  _field: Field,
  _rowIndex: number,
  _replaceVariables: InterpolateFunction | undefined
): Array<ActionModel<Field>> => {
  return [];
};
