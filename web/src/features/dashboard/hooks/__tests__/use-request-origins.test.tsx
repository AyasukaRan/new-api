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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import type {
  RequestOriginDestination,
  RequestOriginPoint,
  RequestOriginRoute,
  RequestOriginsSnapshot,
} from '../../lib/request-origins-api'
import { useRequestOrigins } from '../use-request-origins'

const now = Date.parse('2026-11-30T10:00:00Z')
const encoder = new TextEncoder()
let client: QueryClient
let hidden = false

function point(
  location_id: string,
  last_seen = Math.floor(Date.now() / 1000)
): RequestOriginPoint {
  return {
    location_id,
    country_code: 'CN',
    country: 'China',
    region: 'Beijing',
    city: 'Beijing',
    latitude: 39.9,
    longitude: 116.4,
    count: 1,
    last_seen,
  }
}

function routedRequests(
  count: number,
  host = 'api.example.com',
  destinationId = 'home'
) {
  const source = { ...point('shared-source'), count }
  const destination: RequestOriginDestination = {
    destination_id: destinationId,
    host,
    display_name: 'Home',
    status: 'unmapped',
    location_source: 'dns',
    count,
    last_seen: source.last_seen,
  }
  return {
    points: [source],
    extra: {
      destinations: [destination],
      routes: [
        {
          source_location_id: source.location_id,
          destination_id: destination.destination_id,
          count,
          last_seen: source.last_seen,
        },
      ],
    },
  }
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(now)
  hidden = false
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden)
  useAuthStore.getState().auth.setUser({ id: 7, username: 'admin', role: 10 })
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.getState().auth.reset()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

async function liveOrigins(snapshotCursor = 'snapshot-1') {
  let snapshot: RequestOriginsSnapshot = {
    points: [point('historical', now / 1000 - 60)],
    destinations: [],
    total: 10,
    located: 10,
    unmapped: 0,
    private: 0,
    invalid: 0,
    truncated: false,
    sample_start: now / 1000 - 3600,
    cursor: snapshotCursor,
    geoip_available: true,
    geoip_updated_at: now / 1000,
  }
  const streams: {
    controller: ReadableStreamDefaultController<Uint8Array>
    signal: AbortSignal
    cursor: string
  }[] = []
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    if (String(url).endsWith('/stream')) {
      const signal = config?.signal as AbortSignal
      return {
        data: new ReadableStream<Uint8Array>({
          start(controller) {
            streams.push({
              controller,
              signal,
              cursor: String((config?.params as { cursor?: string })?.cursor),
            })
            signal.addEventListener(
              'abort',
              () => {
                try {
                  controller.close()
                } catch {
                  /* An errored stream is already closed. */
                }
              },
              { once: true }
            )
            controller.enqueue(encoder.encode('event: ready\ndata: {}\n\n'))
          },
        }),
      }
    }
    return { data: { success: true, data: snapshot } }
  })
  function Wrapper(props: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    )
  }
  const hook = renderHook(
    ({ paused }) => useRequestOrigins({ hours: 24, paused }),
    { initialProps: { paused: false }, wrapper: Wrapper }
  )
  await waitFor(() => expect(hook.result.current.status).toBe('live'))
  return {
    ...hook,
    streams,
    get,
    baseline: (cursor: string) => {
      snapshot = { ...snapshot, cursor }
    },
    emit: async (
      cursor: string,
      points: RequestOriginPoint[],
      extra?: {
        emitted_at?: number
        destinations?: RequestOriginDestination[]
        routes?: RequestOriginRoute[]
      }
    ) => {
      await act(async () => {
        streams
          .at(-1)
          ?.controller.enqueue(
            encoder.encode(
              `event: origins\ndata: ${JSON.stringify({ cursor, points, emitted_at: Math.floor(Date.now() / 1000), ...extra })}\n\n`
            )
          )
      })
    },
  }
}

test('historical totals stay visible while live pulses expire independently under continuous traffic', async () => {
  const view = await liveOrigins()
  expect(view.result.current.pulses).toEqual([])
  expect(view.result.current.query.data?.total).toBe(10)
  vi.useFakeTimers()
  await view.emit('first', [point('first')])
  await act(async () => vi.advanceTimersByTimeAsync(2000))
  await view.emit('second', [point('second')])
  await act(async () => vi.advanceTimersByTimeAsync(1001))
  expect(view.result.current.pulses.map((pulse) => pulse.location_id)).toEqual([
    'second',
  ])
  expect(view.result.current.pulses[0]).toMatchObject({
    started_at: now + 2000,
    expires_at: now + 5000,
  })
  expect(view.result.current.query.data?.total).toBe(10)
  await act(async () => vi.advanceTimersByTimeAsync(2000))
  expect(view.result.current.pulses).toEqual([])
})

test('a remount replaces a cached snapshot cursor without adding a fetch to the first mount', async () => {
  const first = await liveOrigins('cached-snapshot')
  expect(
    first.get.mock.calls.filter(([url]) => !String(url).endsWith('/stream'))
  ).toHaveLength(1)
  await act(async () => first.unmount())
  first.get.mockClear()
  vi.setSystemTime(now + 500)

  const remount = await liveOrigins('fresh-remount-snapshot')
  expect(remount.streams[0].cursor).toBe('fresh-remount-snapshot')
  expect(
    remount.get.mock.calls.filter(([url]) => !String(url).endsWith('/stream'))
  ).toHaveLength(1)
  expect(remount.result.current.pulses).toEqual([])
})

test('repeated batches do not animate twice but distinct batches in the same second do', async () => {
  const view = await liveOrigins()
  const current = point('same-source')
  await view.emit('batch-1', [current])
  await view.emit('batch-1', [current])
  expect(view.result.current.pulses).toHaveLength(1)
  await view.emit('batch-2', [current])
  expect(view.result.current.pulses).toHaveLength(2)
  expect(
    new Set(view.result.current.pulses.map((pulse) => pulse.pulse_id)).size
  ).toBe(2)
})

test('old records in a newly received batch do not pretend to be live traffic', async () => {
  const view = await liveOrigins()
  await view.emit('late-backlog', [point('old', now / 1000 - 30)])
  expect(view.result.current.pulses).toEqual([])
  await view.emit('fresh', [point('current')])
  expect(view.result.current.pulses.map((pulse) => pulse.location_id)).toEqual([
    'current',
  ])
})

test('server timestamps determine freshness even when the browser clock differs', async () => {
  const view = await liveOrigins()
  const serverNow = now / 1000 - 7200
  await view.emit(
    'server-batch',
    [point('server-fresh', serverNow), point('server-stale', serverNow - 30)],
    { emitted_at: serverNow }
  )
  expect(view.result.current.pulses.map((pulse) => pulse.location_id)).toEqual([
    'server-fresh',
  ])
  expect(view.result.current.pulses[0]).toMatchObject({
    started_at: now,
    expires_at: now + 3000,
  })
})

test('an unlocated Host retains its route identity so configured map coordinates can be used', async () => {
  const view = await liveOrigins()
  const source = point('manual-source')
  const destination: RequestOriginDestination = {
    destination_id: 'manual-host',
    host: 'manual.example.com',
    display_name: 'Manual host',
    status: 'unmapped',
    location_source: 'dns',
    count: 1,
    last_seen: source.last_seen,
  }
  await view.emit('manual-route', [source], {
    destinations: [destination],
    routes: [
      {
        source_location_id: source.location_id,
        destination_id: destination.destination_id,
        count: 1,
        last_seen: source.last_seen,
      },
    ],
  })
  expect(view.result.current.pulses).toHaveLength(1)
  expect(view.result.current.pulses[0].destination).toEqual(destination)
})

test('pause clears pulses and resume connects using a fresh snapshot rather than the previous cursor', async () => {
  const view = await liveOrigins()
  await view.emit('before-pause', [point('first')])
  await act(async () => view.rerender({ paused: true }))
  expect(view.result.current.pulses).toEqual([])
  expect(view.streams[0].signal.aborted).toBe(true)
  view.baseline('after-pause-snapshot')
  await act(async () => view.rerender({ paused: false }))
  await waitFor(() => expect(view.streams).toHaveLength(2))
  expect(view.streams[1].cursor).toBe('after-pause-snapshot')
  expect(view.result.current.pulses).toEqual([])
})

test('a hidden tab clears activity and resumes with a fresh cursor instead of replaying its backlog', async () => {
  const view = await liveOrigins()
  await view.emit('before-hidden', [point('first')])
  await act(async () => {
    hidden = true
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(view.result.current.pulses).toEqual([])
  view.baseline('visible-snapshot')
  await act(async () => {
    hidden = false
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await waitFor(() => expect(view.streams).toHaveLength(2))
  expect(view.streams[1].cursor).toBe('visible-snapshot')
})

test('disconnect immediately clears pulses and the retry starts at a fresh snapshot', async () => {
  const view = await liveOrigins()
  vi.useFakeTimers()
  await view.emit('before-disconnect', [point('first')])
  await act(async () => view.streams[0].controller.error(new Error('offline')))
  expect(view.result.current.status).toBe('reconnecting')
  expect(view.result.current.pulses).toEqual([])
  view.baseline('reconnected-snapshot')
  await act(async () => vi.advanceTimersByTimeAsync(1000))
  expect(view.streams).toHaveLength(2)
  expect(view.streams[1].cursor).toBe('reconnected-snapshot')
})

test('GeoIP becoming unavailable immediately removes active pulses', async () => {
  const view = await liveOrigins()
  await view.emit('active', [point('first')])
  await act(async () => {
    client.setQueriesData<RequestOriginsSnapshot>(
      { queryKey: ['dashboard', 'request-origins'] },
      (previous) => previous && { ...previous, geoip_available: false }
    )
  })
  await waitFor(() =>
    expect(view.result.current.query.data?.geoip_available).toBe(false)
  )
  expect(view.result.current.pulses).toEqual([])
})

test('live animation is bounded to sixty pulses while keeping the latest requests', async () => {
  const view = await liveOrigins()
  await view.emit(
    'burst',
    Array.from({ length: 61 }, (_, index) => point(`source-${index}`))
  )
  expect(view.result.current.pulses).toHaveLength(60)
  expect(view.result.current.pulses[0].location_id).toBe('source-1')
  expect(view.result.current.pulses.at(-1)?.location_id).toBe('source-60')
})

test('concurrent requests in one aggregated route receive distinct single-request pulses and lanes', async () => {
  const view = await liveOrigins()
  const batch = routedRequests(3)
  await view.emit('parallel-three', batch.points, batch.extra)
  expect(view.result.current.pulses).toHaveLength(3)
  expect(view.result.current.pulses.map((pulse) => pulse.count)).toEqual([
    1, 1, 1,
  ])
  expect(view.result.current.pulses.map((pulse) => pulse.lane)).toEqual([
    0, 1, 2,
  ])
  expect(
    new Set(view.result.current.pulses.map((pulse) => pulse.pulse_id)).size
  ).toBe(3)
})

test('concurrent requests keep their lanes when later batches arrive and earlier pulses expire', async () => {
  const view = await liveOrigins()
  vi.useFakeTimers()
  const initial = routedRequests(2)
  await view.emit('first-two', initial.points, initial.extra)
  await act(async () => vi.advanceTimersByTimeAsync(1000))
  const sameHost = routedRequests(1, ' API.EXAMPLE.COM ', 'same-host-alias')
  await view.emit('later-one', sameHost.points, sameHost.extra)
  const survivor = view.result.current.pulses.at(-1)
  expect(survivor?.lane).toBe(2)
  await act(async () => vi.advanceTimersByTimeAsync(2001))
  expect(
    view.result.current.pulses.map((pulse) => [pulse.pulse_id, pulse.lane])
  ).toEqual([[survivor?.pulse_id, 2]])

  const next = routedRequests(1)
  await view.emit('reuse-expired-slot', next.points, next.extra)
  expect(view.result.current.pulses.map((pulse) => pulse.lane)).toEqual([2, 0])
  expect(view.result.current.pulses[0].pulse_id).toBe(survivor?.pulse_id)
})

test('zero and huge aggregated counts remain bounded and unlocated sources never invent destinations', async () => {
  const view = await liveOrigins()
  const empty = routedRequests(0)
  await view.emit(
    'no-requests',
    [...empty.points, { ...point('point-only'), count: 0 }],
    empty.extra
  )
  expect(view.result.current.pulses).toEqual([])

  const large = routedRequests(Number.MAX_SAFE_INTEGER)
  await view.emit('many-requests', large.points, large.extra)
  expect(view.result.current.pulses).toHaveLength(60)
  expect(view.result.current.pulses.every((pulse) => pulse.count === 1)).toBe(
    true
  )
  expect(
    new Set(view.result.current.pulses.map((pulse) => pulse.lane)).size
  ).toBe(60)

  await view.emit('point-requests', [{ ...point('point-only'), count: 3 }])
  const points = view.result.current.pulses.filter(
    (pulse) => pulse.location_id === 'point-only'
  )
  expect(view.result.current.pulses).toHaveLength(60)
  expect(points.map((pulse) => pulse.lane)).toEqual([0, 1, 2])
  expect(
    points.every(
      (pulse) => pulse.destination === undefined && pulse.count === 1
    )
  ).toBe(true)
})
