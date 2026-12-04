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
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { DashboardAnalyticsScope } from '@/features/dashboard/types'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { FlowCharts } from '../flow-charts'

// Canvas chart rendering is external to the controls and data projection under test.
vi.mock('@visactor/react-vchart', () => ({
  VChart: (props: { spec: { data: unknown } }) => (
    <output aria-label='Rendered flow'>
      {JSON.stringify(props.spec.data)}
    </output>
  ),
}))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

const client = new QueryClient({
  defaultOptions: { queries: { retry: false } },
})
beforeEach(() => localStorage.clear())
afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

it('restricts cost controls and financial summary to administrators when the session role changes', async () => {
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
  const request = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: [
        {
          user_id: 2,
          username: 'fp',
          model_name: 'claude-opus-5-5',
          channel_id: 1,
          use_group: 'default',
          quota: 100,
          count: 1,
          token_used: 20,
          finance: {
            cost_quota: 130,
            profit_quota: -30,
            covered_revenue_quota: 100,
            recorded_count: 1,
            actual_count: 1,
            estimated_count: 0,
            unrecorded_count: 0,
          },
        },
      ],
    },
  })
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: 10, quota: 0 })
  const user = userEvent.setup()
  render(
    <QueryClientProvider client={client}>
      <FlowCharts
        filters={{
          start_timestamp: new Date('2026-10-28T00:00:00Z'),
          end_timestamp: new Date('2026-10-29T00:00:00Z'),
          time_granularity: 'hour',
          username: 'fp',
        }}
      />
    </QueryClientProvider>
  )
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith('/api/data/flow', expect.anything())
  )
  expect(
    screen.getByRole('region', { name: 'Financial summary' })
  ).toBeInTheDocument()
  await user.click(screen.getByRole('tab', { name: 'Upstream cost' }))
  expect(screen.getByRole('tab', { name: 'Upstream cost' })).toHaveAttribute(
    'aria-selected',
    'true'
  )

  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 2, username: 'fp', role: 1, quota: 0 })
  )
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      '/api/data/flow/self',
      expect.anything()
    )
  )
  expect(
    screen.queryByRole('tab', { name: 'Upstream cost' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('region', { name: 'Financial summary' })
  ).not.toBeInTheDocument()
  expect(screen.getByRole('tab', { name: 'By quota' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  expect(
    request.mock.calls.find(([url]) => url === '/api/data/flow/self')?.[1]
      ?.params
  ).not.toHaveProperty('username')

  request.mockClear()
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 3, username: 'alice', role: 1, quota: 0 })
  )
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      '/api/data/flow/self',
      expect.anything()
    )
  )
  expect(request.mock.calls[0][1]?.params).not.toHaveProperty('username')
})

const nativeScope: DashboardAnalyticsScope = {
  from: 1790035200000,
  to: 1790121600000,
  users: ['alice', 'bob'],
  models: ['model-a'],
  groups: ['default'],
  channels: [2, 3],
  nodes: ['home'],
  editing: false,
}
const keyOptions = {
  metric: 'tokens' as const,
  dimensions: ['channel', 'channel_key'] as Array<'channel' | 'channel_key'>,
  topNodeLimit: 10,
  overflowMode: 'aggregate' as const,
}

it('refreshes pending key tuples promptly, returns to the normal interval when ready, and preserves filter scope', async () => {
  vi.useFakeTimers()
  const request = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: [],
      coverage: [
        {
          channel_id: 2,
          channel: 'DeepSeek',
          status: 'partial',
          reason: 'channel_key_aggregation_pending',
        },
      ],
    },
  })
  useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role: 100 })
  const view = render(
    <QueryClientProvider client={client}>
      <FlowCharts
        embedded
        scope={nativeScope}
        options={keyOptions}
        width={400}
        height={300}
      />
    </QueryClientProvider>
  )
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(
    screen.getByText('DeepSeek: Key consumption is being prepared.')
  ).toBeVisible()
  expect(request).toHaveBeenCalledTimes(1)
  expect(request).toHaveBeenCalledWith('/api/data/flow', {
    params: {
      start_timestamp: 1790035200,
      end_timestamp: 1790121599,
      default_time: 'hour',
      username: undefined,
      include_channel_keys: 1,
      users: ['alice', 'bob'],
      models: ['model-a'],
      groups: ['default'],
      channels: [2, 3],
      nodes: ['home'],
    },
    paramsSerializer: { indexes: null },
  })
  expect(screen.queryByText('No flow data available')).toBeNull()
  expect(
    screen.queryByRole('tablist', { name: 'Flow width metric' })
  ).toBeNull()
  expect(screen.queryByRole('region', { name: 'Financial summary' })).toBeNull()
  request.mockResolvedValue({
    data: {
      success: true,
      data: [
        {
          user_id: 2,
          username: 'alice',
          model_name: 'model-a',
          channel_id: 2,
          channel_name: 'DeepSeek',
          channel_key_identity: 'key-one',
          channel_key_name: 'Key #1 · sk-***fixture',
          use_group: 'default',
          count: 1,
          token_used: 20,
          quota: 100,
        },
      ],
      coverage: [
        {
          channel_id: 2,
          channel: 'DeepSeek',
          status: 'partial',
          reason: 'channel_key_recorded_usage',
        },
      ],
    },
  })
  await act(() => vi.advanceTimersByTimeAsync(1_998))
  expect(request).toHaveBeenCalledTimes(1)
  await act(() => vi.advanceTimersByTimeAsync(2))
  expect(request).toHaveBeenCalledTimes(2)
  expect(
    screen.queryByText('DeepSeek: Key consumption is being prepared.')
  ).toBeNull()
  expect(screen.getByLabelText('Rendered flow')).toHaveTextContent('Key #1')
  await act(() => vi.advanceTimersByTimeAsync(59_998))
  expect(request).toHaveBeenCalledTimes(2)
  await act(() => vi.advanceTimersByTimeAsync(2))
  expect(request).toHaveBeenCalledTimes(3)
  request.mockResolvedValue({
    data: {
      success: true,
      data: [],
      coverage: [
        {
          channel_id: 2,
          channel: 'DeepSeek',
          status: 'partial',
          reason: 'channel_key_aggregation_pending',
        },
      ],
    },
  })
  view.rerender(
    <QueryClientProvider client={client}>
      <FlowCharts
        embedded
        scope={{ ...nativeScope, users: ['charlie'] }}
        options={{ ...keyOptions, dimensions: ['model', 'channel'] }}
      />
    </QueryClientProvider>
  )
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(request).toHaveBeenLastCalledWith(
    '/api/data/flow',
    expect.objectContaining({
      params: expect.objectContaining({
        include_channel_keys: 1,
        users: ['charlie'],
        models: ['model-a'],
        channels: [2, 3],
      }),
    })
  )
  expect(
    screen.getByText('DeepSeek: Key consumption is being prepared.')
  ).toBeVisible()
  expect(screen.queryByLabelText('Rendered flow')).toBeNull()
  request.mockRejectedValueOnce(new Error('Temporary failure'))
  await act(() => vi.advanceTimersByTimeAsync(2_000))
  expect(request).toHaveBeenCalledTimes(5)
  await act(() => vi.advanceTimersByTimeAsync(2_000))
  expect(request).toHaveBeenCalledTimes(5)
})

it.each([0, 500])(
  'keeps a 31-day native interval within the inclusive-second report limit (%i ms offset)',
  async (offset) => {
    const request = vi
      .spyOn(api, 'get')
      .mockResolvedValue({ data: { success: true, data: [] } })
    useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role: 100 })
    const from = nativeScope.from + offset
    const to = from + 31 * 24 * 60 * 60 * 1000
    render(
      <QueryClientProvider client={client}>
        <FlowCharts
          embedded
          scope={{ ...nativeScope, from, to }}
          options={keyOptions}
        />
      </QueryClientProvider>
    )
    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    const params = request.mock.calls[0][1]?.params as {
      start_timestamp: number
      end_timestamp: number
    }
    expect(params.start_timestamp).toBe(Math.ceil(from / 1000))
    expect(params.end_timestamp).toBe(Math.ceil(to / 1000) - 1)
    expect(params.start_timestamp * 1000).toBeGreaterThanOrEqual(from)
    expect(params.end_timestamp * 1000).toBeLessThan(to)
    expect(params.end_timestamp + 1 - params.start_timestamp).toBe(
      31 * 24 * 60 * 60
    )
  }
)

it('does not request channel key data without channel-read permission or pretend costs are known', async () => {
  const request = vi.spyOn(api, 'get')
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: 10,
    permissions: { admin_permissions: { channel: { read: false } } },
  })
  const view = render(
    <QueryClientProvider client={client}>
      <FlowCharts embedded scope={nativeScope} options={keyOptions} />
    </QueryClientProvider>
  )
  expect(
    screen.getByText('You do not have permission to perform this action.')
  ).toBeVisible()
  expect(request).not.toHaveBeenCalled()
  act(() => {
    useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role: 100 })
    view.rerender(
      <QueryClientProvider client={client}>
        <FlowCharts
          embedded
          scope={nativeScope}
          options={{ ...keyOptions, metric: 'cost' }}
        />
      </QueryClientProvider>
    )
  })
  expect(
    screen.getByText(
      'Upstream cost is unavailable when channel keys are included.'
    )
  ).toBeVisible()
  expect(request).not.toHaveBeenCalled()
})

it('keeps old flows by default and requests channel key history only after selecting that stage', async () => {
  const request = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [] } })
  useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role: 100 })
  render(
    <QueryClientProvider client={client}>
      <FlowCharts />
    </QueryClientProvider>
  )
  await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
  expect(request.mock.calls[0][1]?.params).not.toHaveProperty(
    'include_channel_keys'
  )
  const toggle = screen.getByRole('button', { name: 'Channel Key' })
  expect(toggle).toHaveAttribute('aria-pressed', 'false')
  await userEvent.setup().click(toggle)
  await waitFor(() => expect(request).toHaveBeenCalledTimes(2))
  expect(request.mock.calls[1][1]?.params).toHaveProperty(
    'include_channel_keys',
    1
  )
  expect(screen.queryByRole('tab', { name: 'Upstream cost' })).toBeNull()
})
