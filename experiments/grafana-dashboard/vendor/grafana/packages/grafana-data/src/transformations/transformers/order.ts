export enum OrderByMode {
  Manual = 'manual',
  Auto = 'auto',
}

export enum Order {
  Off = 'off',
  Asc = 'asc',
  Desc = 'desc',
}

export enum OrderByType {
  Name = 'name',
  Label = 'label',
}

export interface OrderByItem {
  type: OrderByType;
  name?: string;
  desc?: boolean;
}

export interface OrderFieldsTransformerOptions {
  indexByName?: Record<string, number>;
  orderByMode?: OrderByMode;
  orderBy?: OrderByItem[];
}

export const createOrderFieldsComparer = (indexByName: Record<string, number>) => (a: string, b: string) =>
  indexOfField(a, indexByName) - indexOfField(b, indexByName);

const indexOfField = (fieldName: string, indexByName: Record<string, number>) => {
  if (Number.isInteger(indexByName[fieldName])) {
    return indexByName[fieldName];
  }
  return Number.MAX_SAFE_INTEGER;
};
