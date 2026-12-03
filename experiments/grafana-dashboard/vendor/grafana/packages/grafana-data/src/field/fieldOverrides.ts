import { anyToNumber, type DataFrame, type NumericRange, FieldType, NullValueMode } from '@grafana/data';

export function findNumericFieldMinMax(data: DataFrame[]): NumericRange {
  let min: number | null = Infinity;
  let max: number | null = -Infinity;

  for (const frame of data) {
    for (const field of frame.fields) {
      if (field.type === FieldType.number) {
        const nullAsZero = field.config.nullValueMode === NullValueMode.AsZero;
        const vals = field.values;

        for (let i = 0; i < vals.length; i++) {
          let v = vals[i];
          // Transformations can leave strings such as "200" or "" in a number field
          if (typeof v === 'string') {
            v = anyToNumberOrUndefined(v);
          }

          if (v === null) {
            if (nullAsZero) {
              if (min! > 0) {
                min = 0;
              }
              if (max! < 0) {
                max = 0;
              }
            }
          } else if (typeof v === 'number' && !Number.isNaN(v)) {
            if (min! > v) {
              min = v;
            }
            if (max! < v) {
              max = v;
            }
          }
        }
      }
    }
  }

  if (min === Infinity) {
    min = null;
  }

  if (max === -Infinity) {
    max = null;
  }

  return { min, max, delta: (max ?? 0) - (min ?? 0) };
}

/**
 * Will return any value as a number, or undefined when it is not a number
 */
function anyToNumberOrUndefined(value: unknown): number | undefined {
  // lodash turns whitespace-only strings into 0
  if (typeof value === 'string' && value.trim() === '') {
    return undefined;
  }

  const num = anyToNumber(value);
  return isNaN(num) ? undefined : num;
}
