/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { expect, test } from 'vitest'

import { toIntlLocale } from '@/i18n/languages'

import { formatCompactNumber } from '../format'

test.each([
  [0, '0'],
  [999, '999'],
  [999.95, '999.95'],
  [1_000, '1K'],
  [1_249, '1.2K'],
  [999_949, '999.9K'],
  [999_950, '1M'],
  [1_250_000, '1.3M'],
  [999_950_000, '1G'],
  [1_200_000_000, '1.2G'],
  [-999_950, '-1M'],
  [null, '-'],
  [undefined, '-'],
  [Number.NaN, '-'],
])('SI count %s is displayed as %s', (value, expected) => {
  expect(formatCompactNumber(value, 'en', { notation: 'si' })).toBe(expected)
})

test.each([
  ['en', '1.2G'],
  ['zhCN', '1.2G'],
  ['zhTW', '1.2G'],
  ['fr', '1,2G'],
  ['ja', '1.2G'],
  ['ru', '1,2G'],
  ['vi', '1,2G'],
  ['not a language', '1.2G'],
])(
  'SI notation keeps K/M/G with the valid locale for %s',
  (language, expected) => {
    expect(
      formatCompactNumber(1_200_000_000, toIntlLocale(language), {
        notation: 'si',
      })
    ).toBe(expected)
  }
)

test('default compact notation keeps existing localized units', () => {
  expect(formatCompactNumber(1_200_000_000, 'en')).toBe('1.2B')
  expect(formatCompactNumber(1_200_000_000, toIntlLocale('zhCN'))).toBe('12亿')
  expect(formatCompactNumber(1_200_000_000, toIntlLocale('zhTW'))).toBe('12億')
  expect(
    formatCompactNumber(Number.POSITIVE_INFINITY, 'en', { notation: 'si' })
  ).toBe('∞')
})
