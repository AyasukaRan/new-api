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
import { describe, expect, it, test } from 'vitest'

import type { QuotaDataItem } from '@/features/dashboard/types'
import type { TimeGranularity } from '@/lib/time'

import {
  buildChartTimeDomain,
  processChartData,
  processUserChartData,
} from '../charts'

function timestamp(localDate: string): number {
  return new Date(localDate).getTime() / 1000
}

type TrendPoint = { Time: string; Model: string; Count: number }
type UsagePoint = { Time: string; rawQuota: number }

it('uses the selected hourly window for sparse model and source series with different last observations', () => {
  const start = timestamp('2026-09-22T00:00:00')
  const timeDomain = buildChartTimeDomain(
    { start_timestamp: start, end_timestamp: start + 3 * 3600 },
    'hour'
  )
  const models = processChartData(
    [{ model_name: 'deepseek-flash', created_at: start, count: 4, quota: 100 }],
    'hour',
    undefined,
    undefined,
    timeDomain
  )
  const sources = processChartData(
    [
      {
        model_name: 'Python Requests',
        created_at: start + 2 * 3600,
        count: 3,
        quota: 75,
      },
    ],
    'hour',
    undefined,
    undefined,
    timeDomain
  )
  const modelPoints = models.spec_model_line.data[0].values as TrendPoint[]
  const sourcePoints = sources.spec_model_line.data[0].values as TrendPoint[]

  expect(modelPoints.map((point) => point.Time)).toEqual([
    '09-22 00:00',
    '09-22 01:00',
    '09-22 02:00',
    '09-22 03:00',
  ])
  expect(sourcePoints.map((point) => point.Time)).toEqual(
    modelPoints.map((point) => point.Time)
  )
  expect(modelPoints.map((point) => point.Count)).toEqual([4, 0, 0, 0])
  expect(sourcePoints.map((point) => point.Count)).toEqual([0, 0, 3, 0])
  for (const spec of [models.spec_line, models.spec_area]) {
    const points = spec.data[0].values as UsagePoint[]
    expect(points.map((point) => point.Time)).toEqual(
      modelPoints.map((point) => point.Time)
    )
    expect(points.reduce((sum, point) => sum + point.rawQuota, 0)).toBe(4)
  }
})

it('keeps the first overlapping hour when the ledger clips its values to the selected seconds', () => {
  const hour = Date.UTC(2026, 10, 20, 0) / 1000
  const domain = buildChartTimeDomain(
    { start_timestamp: hour + 2700, end_timestamp: hour + 8000 },
    'hour'
  )
  expect(domain?.buckets.map((bucket) => bucket.start)).toEqual([
    hour,
    hour + 3600,
    hour + 7200,
  ])
  expect(
    buildChartTimeDomain(
      { start_timestamp: hour + 1200, end_timestamp: hour + 1800 },
      'hour'
    )?.buckets.map((bucket) => bucket.start)
  ).toEqual([hour])
})

it('includes clipped first-hour amounts in both the model trend and total without scaling them again', () => {
  const hour = Date.UTC(2026, 10, 20, 0) / 1000
  const domain = buildChartTimeDomain(
    { start_timestamp: hour + 1200, end_timestamp: hour + 4500 },
    'hour'
  )
  const chart = processChartData(
    [
      { model_name: 'ds', created_at: hour - 3600, quota: 999 },
      { model_name: 'ds', created_at: hour, quota: 5 },
      { model_name: 'ds', created_at: hour + 3600, quota: 7 },
      { model_name: 'ds', created_at: hour + 7200, quota: 999 },
    ],
    'hour',
    undefined,
    undefined,
    domain,
    'quota'
  )
  const points = chart.spec_model_line.data[0].values as TrendPoint[]
  expect(points.map((point) => point.Count)).toEqual([5, 7])
  expect(
    (chart.spec_line.data[0].values as UsagePoint[]).reduce(
      (sum, point) => sum + point.rawQuota,
      0
    )
  ).toBe(12)
})

it('aggregates hourly requests into shared daily and weekly buckets without losing totals', () => {
  const start = timestamp('2026-09-21T00:00:00')
  const end = timestamp('2026-09-29T23:59:59')
  const data = [
    {
      model_name: 'Python Requests',
      created_at: start + 3600,
      count: 2,
      quota: 10,
    },
    {
      model_name: 'Python Requests',
      created_at: start + 2 * 3600,
      count: 3,
      quota: 20,
    },
    {
      model_name: 'Python Requests',
      created_at: timestamp('2026-09-28T12:00:00'),
      count: 4,
      quota: 30,
    },
  ]
  const range = { start_timestamp: start, end_timestamp: end }
  const daily = processChartData(
    data,
    'day',
    undefined,
    undefined,
    buildChartTimeDomain(range, 'day')
  )
  const weekly = processChartData(
    data,
    'week',
    undefined,
    undefined,
    buildChartTimeDomain(range, 'week')
  )
  expect(daily.totalDisplay).toBe('9')
  expect(daily.spec_line.tooltip.mark.content[0].value({ rawQuota: 9 })).toBe(
    '9'
  )
  const dailyPoints = daily.spec_model_line.data[0].values as TrendPoint[]
  const weeklyPoints = weekly.spec_model_line.data[0].values as TrendPoint[]
  expect(dailyPoints).toHaveLength(9)
  expect(
    dailyPoints.filter((point) => point.Count).map((point) => point.Count)
  ).toEqual([5, 4])
  expect(weeklyPoints.map((point) => point.Count)).toEqual([5, 4])
  expect(weekly.totalDisplay).toBe('9')
  expect(
    (weekly.spec_area.data[0].values as UsagePoint[]).reduce(
      (sum, point) => sum + point.rawQuota,
      0
    )
  ).toBe(9)
})

it('keeps cross-year buckets chronological and distinct rather than sorting month labels', () => {
  const start = timestamp('2026-12-31T23:00:00')
  const end = timestamp('2027-01-01T01:00:00')
  const data = [
    { model_name: 'Codex CLI', created_at: start, count: 2, quota: 10 },
    { model_name: 'Codex CLI', created_at: end, count: 5, quota: 20 },
  ]
  const chart = processChartData(
    data,
    'hour',
    undefined,
    undefined,
    buildChartTimeDomain({ start_timestamp: start, end_timestamp: end }, 'hour')
  )
  const trend = chart.spec_model_line.data[0].values as TrendPoint[]
  expect(trend.map((point) => point.Count)).toEqual([2, 0, 5])
  expect(trend[0].Time).toContain('2026-12-31')
  expect(trend[2].Time).toContain('2027-01-01')
  expect(
    (chart.spec_line.data[0].values as UsagePoint[]).map((point) => point.Time)
  ).toEqual(trend.map((point) => point.Time))
})

it('bounds a multi-year hourly chart by combining adjacent buckets and preserving every request and quota', () => {
  const start = timestamp('2025-01-01T00:00:00')
  const middle = timestamp('2026-01-01T00:00:00')
  const end = timestamp('2027-01-01T00:00:00')
  const data = [
    { model_name: 'Codex CLI', created_at: start, count: 2, quota: 10 },
    { model_name: 'Codex CLI', created_at: middle, count: 3, quota: 20 },
    { model_name: 'Codex CLI', created_at: end, count: 5, quota: 30 },
  ]
  const chart = processChartData(
    data,
    'hour',
    undefined,
    undefined,
    buildChartTimeDomain({ start_timestamp: start, end_timestamp: end }, 'hour')
  )
  const trend = chart.spec_model_line.data[0].values as TrendPoint[]
  expect(trend.length).toBeLessThanOrEqual(512)
  expect(trend.reduce((sum, point) => sum + point.Count, 0)).toBe(10)
  expect(
    trend.filter((point) => point.Count).map((point) => point.Count)
  ).toEqual([2, 3, 5])
  expect(new Set(trend.map((point) => point.Time)).size).toBe(trend.length)
  expect(
    (chart.spec_area.data[0].values as UsagePoint[]).reduce(
      (sum, point) => sum + point.rawQuota,
      0
    )
  ).toBe(10)
})

it('uses actual token volume in model trends, shares, rankings and both distribution charts', () => {
  const start = timestamp('2026-11-20T06:00:00')
  const domain = buildChartTimeDomain(
    { start_timestamp: start, end_timestamp: start + 3600 },
    'hour'
  )
  const rows = [
    {
      created_at: start,
      model_name: 'bulk',
      token_used: 1000,
      count: 1,
      quota: 0,
    },
    {
      created_at: start,
      model_name: 'small',
      token_used: 9,
      count: 20,
      quota: 80000,
    },
    {
      created_at: start + 3600,
      model_name: 'bulk',
      token_used: 3,
      count: 1,
      quota: 1,
    },
  ]
  const charts = processChartData(
    rows,
    'hour',
    undefined,
    undefined,
    domain,
    'tokens'
  )
  expect(charts.totalDisplay).toBe('1,012')
  expect(charts.spec_pie.data[0].values).toEqual([
    { type: 'bulk', value: 1003 },
    { type: 'small', value: 9 },
  ])
  expect(charts.spec_rank_bar.data[0].values).toEqual([
    { Model: 'bulk', Count: 1003 },
    { Model: 'small', Count: 9 },
  ])
  const trend = charts.spec_model_line.data[0].values as TrendPoint[]
  expect(
    trend.filter((point) => point.Model === 'bulk').map((point) => point.Count)
  ).toEqual([1000, 3])
  for (const chart of [charts.spec_line, charts.spec_area]) {
    expect(chart.data[0].values).toContainEqual(
      expect.objectContaining({ Model: 'bulk', Usage: 1000 })
    )
    expect(chart.tooltip.mark.content[0].value({ rawQuota: 1000 })).toBe(
      '1,000'
    )
  }
})

it('keeps the largest six series legible and preserves all other traffic in the same remainder across charts', () => {
  const start = timestamp('2026-11-20T06:00:00')
  const rows = [80, 70, 60, 50, 40, 30, 20, 10].map((count) => ({
    model_name: String(count),
    created_at: start,
    count,
    quota: 500000,
  }))
  const chart = processChartData(
    rows,
    'hour',
    undefined,
    undefined,
    buildChartTimeDomain(
      { start_timestamp: start, end_timestamp: start },
      'hour'
    ),
    'requests'
  )
  expect(chart.totalDisplay).toBe('360')
  expect(chart.spec_pie.data[0].values.at(-1)).toEqual({
    type: 'Other',
    value: 30,
  })
  expect(chart.spec_model_line.data[0].values.at(-1)).toMatchObject({
    Model: 'Other',
    Count: 30,
  })
  for (const spec of [chart.spec_line, chart.spec_area]) {
    expect(spec.data[0].values).toHaveLength(7)
    expect(spec.data[0].values.at(-1)).toMatchObject({
      Model: 'Other',
      Usage: 30,
      TimeSum: 360,
    })
  }
})

const cases: Array<{
  granularity: TimeGranularity
  start: string
  interval: number
  labels: string[]
}> = [
  {
    granularity: 'hour',
    start: '2025-12-31T20:00:00',
    interval: 3600,
    labels: [
      '12-31 20:00',
      '12-31 21:00',
      '12-31 22:00',
      '12-31 23:00',
      '01-01 00:00',
      '01-01 01:00',
      '01-01 02:00',
      '01-01 03:00',
    ],
  },
  {
    granularity: 'day',
    start: '2025-12-27T12:00:00',
    interval: 86400,
    labels: [
      '12-27',
      '12-28',
      '12-29',
      '12-30',
      '12-31',
      '01-01',
      '01-02',
      '01-03',
    ],
  },
  {
    granularity: 'week',
    start: '2025-11-29T12:00:00',
    interval: 604800,
    labels: [
      '11-29 - 12-05',
      '12-06 - 12-12',
      '12-13 - 12-19',
      '12-20 - 12-26',
      '12-27 - 01-02',
      '01-03 - 01-09',
      '01-10 - 01-16',
      '01-17 - 01-23',
    ],
  },
]

function unorderedUsage(start: string, interval: number): QuotaDataItem[] {
  const first = new Date(start).getTime() / 1000
  const rows = Array.from({ length: 8 }, (_, i) => ({
    created_at: first + i * interval,
    model_name: 'model-a',
    username: 'alice',
    quota: (i + 1) * 500000,
    count: i + 1,
  }))
  // Same hour, or a second hourly record within the same day/week label.
  const duplicate = {
    ...rows[0],
    created_at: first + (interval === 3600 ? 0 : 3600),
    quota: 5000000,
    count: 10,
  }
  return [
    rows[7],
    rows[2],
    duplicate,
    rows[5],
    rows[0],
    rows[6],
    rows[1],
    rows[4],
    rows[3],
  ]
}

describe.each(cases)('dashboard $granularity chart chronology', (scenario) => {
  test('orders model buckets across New Year while aggregating repeated labels', () => {
    const data = unorderedUsage(scenario.start, scenario.interval)
    const original = structuredClone(data)
    const result = processChartData(data, scenario.granularity)

    for (const key of ['spec_line', 'spec_area', 'spec_model_line'] as const) {
      const values: Array<{ Time: string; rawQuota: number; Count: number }> =
        result[key].data[0].values
      expect(values.map((row) => row.Time)).toEqual(scenario.labels)
      expect(
        values.map((row) =>
          key === 'spec_model_line' ? row.Count : row.rawQuota
        )
      ).toEqual([11, 2, 3, 4, 5, 6, 7, 8])
    }
    expect(data).toEqual(original)
  })

  test('orders user buckets across New Year while aggregating repeated labels', () => {
    const data = unorderedUsage(scenario.start, scenario.interval)
    const original = structuredClone(data)
    const result = processUserChartData(data, scenario.granularity)
    const values: Array<{ Time: string; rawQuota: number }> =
      result.spec_user_trend.data[0].values

    expect(values.map((row) => row.Time)).toEqual(scenario.labels)
    expect(values.map((row) => row.rawQuota / 500000)).toEqual([
      11, 2, 3, 4, 5, 6, 7, 8,
    ])
    expect(data).toEqual(original)
  })

  test('keeps the existing seven padded model buckets in chronological order', () => {
    const data = [unorderedUsage(scenario.start, scenario.interval)[0]]
    const result = processChartData(data, scenario.granularity)

    for (const key of ['spec_line', 'spec_area', 'spec_model_line'] as const) {
      const values: Array<{ Time: string; rawQuota: number; Count: number }> =
        result[key].data[0].values
      expect(values.map((row) => row.Time)).toEqual(scenario.labels.slice(1))
      expect(
        values.map((row) =>
          key === 'spec_model_line' ? row.Count : row.rawQuota
        )
      ).toEqual([0, 0, 0, 0, 0, 0, 8])
    }
  })
})

describe('administrator financial charts', () => {
  const start = timestamp('2026-10-28T00:00:00')
  const finance = {
    cost_quota: 650000,
    profit_quota: -150000,
    covered_revenue_quota: 500000,
    recorded_count: 1,
    actual_count: 1,
    estimated_count: 0,
    unrecorded_count: 0,
  }
  const rows: QuotaDataItem[] = [
    {
      created_at: start,
      model_name: 'model-a',
      username: 'fp',
      count: 1,
      quota: 500000,
      finance,
    },
    {
      created_at: start + 3600,
      model_name: 'model-a',
      username: 'fp',
      count: 1,
      quota: 900000,
      finance: {
        ...finance,
        cost_quota: 0,
        profit_quota: 0,
        covered_revenue_quota: 0,
        recorded_count: 0,
        actual_count: 0,
        unrecorded_count: 1,
      },
    },
  ]

  it('keeps actual cost, negative profit and missing-cost gaps separate from revenue', () => {
    const domain = buildChartTimeDomain(
      { start_timestamp: start, end_timestamp: start + 7200 },
      'hour'
    )
    const result = processChartData(
      rows,
      'hour',
      undefined,
      undefined,
      domain,
      'profit'
    )
    expect(
      result.spec_model_line.data[0].values.map(
        (point: { Count: number | null }) => point.Count
      )
    ).toEqual([-150000, null, 0])
    expect(result.spec_rank_bar.data[0].values).toEqual([
      { Model: 'model-a', Count: -150000 },
    ])
    expect(
      result.spec_line.data[0].values.map(
        (point: { Usage: number | null }) => point.Usage
      )
    ).toEqual([-150000, null, 0])
    const grossProfitAxis = result.spec_line.axes.find(
      (axis: { orient: string }) => axis.orient === 'left'
    )
    expect(grossProfitAxis.label.formatMethod(-150000)).toBe('-$0.3')
    const costs = processChartData(
      rows,
      'hour',
      undefined,
      undefined,
      domain,
      'cost'
    )
    expect(costs.spec_rank_bar.data[0].values).toEqual([
      { Model: 'model-a', Count: 650000 },
    ])
    const revenue = processChartData(
      rows,
      'hour',
      undefined,
      undefined,
      domain,
      'quota'
    )
    expect(revenue.spec_rank_bar.data[0].values).toEqual([
      { Model: 'model-a', Count: 1400000 },
    ])
  })

  it('leaves all-unrecorded financial series empty instead of showing zero cost or full profit', () => {
    const result = processChartData(
      [rows[1]],
      'hour',
      undefined,
      undefined,
      undefined,
      'cost'
    )
    expect(result.spec_model_line.data[0].values).toEqual([])
    expect(result.totalDisplay).toBe('Not recorded')
  })

  it('uses recorded cost and signed gross profit for user ranks and preserves missing-cost gaps', () => {
    const result = processUserChartData(rows, 'hour', undefined, 10, 'profit')
    expect(result.spec_user_rank.data[0].values[0].rawQuota).toBe(-150000)
    expect(
      result.spec_user_trend.data[0].values.map(
        (point: { rawQuota: number | null }) => point.rawQuota
      )
    ).toEqual([-150000, null])
  })

  it('shows a point for a single time bucket in model and user trends', () => {
    const domain = buildChartTimeDomain(
      { start_timestamp: start, end_timestamp: start + 86399 },
      'day'
    )
    for (const metric of ['requests', 'profit'] as const) {
      const charts = processChartData(
        [rows[0]],
        'day',
        undefined,
        undefined,
        domain,
        metric
      )
      const users = processUserChartData(
        [rows[0]],
        'day',
        undefined,
        10,
        metric
      )
      for (const spec of [
        charts.spec_model_line,
        charts.spec_area,
        users.spec_user_trend,
      ]) {
        expect(spec.point.visible).toBe(true)
        expect(spec.point.style.visible(spec.data[0].values[0])).toBe(true)
      }
    }
  })

  it.each([2, 3])(
    'shows known points in a %i-bucket series with a gap without marking nulls or continuous series',
    (buckets) => {
      const data = [
        ...rows,
        ...(buckets === 3 ? [{ ...rows[0], created_at: start + 7200 }] : []),
        ...Array.from({ length: buckets }, (_, index) => ({
          ...rows[0],
          created_at: start + index * 3600,
          model_name: 'model-b',
          username: 'other',
        })),
      ]
      const domain = buildChartTimeDomain(
        { start_timestamp: start, end_timestamp: start + (buckets - 1) * 3600 },
        'hour'
      )
      const charts = processChartData(
        data,
        'hour',
        undefined,
        undefined,
        domain,
        'profit'
      )
      const users = processUserChartData(data, 'hour', undefined, 10, 'profit')
      for (const spec of [
        charts.spec_model_line,
        charts.spec_area,
        users.spec_user_trend,
      ]) {
        expect(spec.point.visible).toBe(true)
        const points = spec.data[0].values as Array<Record<string, unknown>>
        const sparse = points.filter(
          (point) => point.Model === 'model-a' || point.User === 'fp'
        )
        const continuous = points.filter(
          (point) => point.Model === 'model-b' || point.User === 'other'
        )
        expect(sparse.map(spec.point.style.visible)).toEqual(
          buckets === 3 ? [true, false, true] : [true, false]
        )
        expect(continuous.map(spec.point.style.visible)).toEqual(
          Array.from({ length: buckets }, () => false)
        )
        expect(sparse[1][spec.yField]).toBeNull()
      }
    }
  )

  it('keeps the overflow series unrecorded when all of its costs are missing in a bucket', () => {
    const complete = Array.from({ length: 6 }, (_, index) => ({
      ...rows[0],
      model_name: `model-${index}`,
      finance: { ...finance, profit_quota: 100000 },
    }))
    const data = [
      ...complete,
      { ...rows[0], model_name: 'overflow' },
      { ...rows[1], model_name: 'overflow' },
    ]
    const domain = buildChartTimeDomain(
      { start_timestamp: start, end_timestamp: start + 3600 },
      'hour'
    )
    const result = processChartData(
      data,
      'hour',
      undefined,
      undefined,
      domain,
      'profit'
    )
    const trend = result.spec_model_line.data[0].values.filter(
      (point: { Model: string }) => point.Model === 'Other'
    )
    const area = result.spec_area.data[0].values.filter(
      (point: { Model: string }) => point.Model === 'Other'
    )
    expect(trend.map((point: { Count: number | null }) => point.Count)).toEqual(
      [-150000, null]
    )
    expect(area.at(-1).Usage).toBeNull()
  })
})
