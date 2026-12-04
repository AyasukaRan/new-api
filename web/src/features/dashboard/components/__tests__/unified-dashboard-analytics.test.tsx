import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import type { DashboardAnalyticsScope } from '@/features/dashboard/types'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { UnifiedDashboardAnalytics } from '../unified-dashboard-analytics'

// Canvas rendering is the external boundary; the reports and data projections remain real.
vi.mock('@visactor/react-vchart', () => ({
  VChart: (props: { spec: { type: string; data: unknown } }) => (
    <output aria-label={`Rendered ${props.spec.type} chart`}>
      {JSON.stringify(props.spec.data)}
    </output>
  ),
}))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

const scope: DashboardAnalyticsScope = {
  from: 1790035200000,
  to: 1790121600000,
  users: [],
  models: [],
  groups: [],
  channels: [],
  nodes: [],
  editing: false,
}
const row = {
  created_at: 1790035200,
  username: 'alice',
  user_id: 2,
  model_name: 'deepseek-flash',
  client_tool: 'Test client',
  use_group: 'default',
  channel_id: 2,
  channel_name: 'DeepSeek',
  count: 3,
  token_used: 300,
  quota: 100000,
}
const observations = new Map<
  string,
  {
    callback: IntersectionObserverCallback
    observer: IntersectionObserver
    target: Element
  }
>()
const disconnect = vi.fn()
let client: QueryClient

beforeEach(async () => {
  await i18next.changeLanguage('en')
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 100 })
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      constructor(private callback: IntersectionObserverCallback) {}
      observe(target: Element) {
        observations.set(target.id, {
          callback: this.callback,
          observer: this as unknown as IntersectionObserver,
          target,
        })
      }
      disconnect() {
        disconnect()
      }
    }
  )
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
})

afterEach(() => {
  cleanup()
  client.clear()
  observations.clear()
  disconnect.mockClear()
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function enter(id: string, isIntersecting = true) {
  const entry = observations.get(id)
  if (!entry) throw new Error(`Missing section ${id}`)
  act(() =>
    entry.callback(
      [{ isIntersecting, target: entry.target } as IntersectionObserverEntry],
      entry.observer
    )
  )
}

function tree(current: DashboardAnalyticsScope = scope) {
  return (
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <UnifiedDashboardAnalytics scope={current} />
      </TooltipProvider>
    </QueryClientProvider>
  )
}

it('defers reports until visible, shares the exact range and username, and keeps only one financial summary', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [row] } })
  const view = render(tree({ ...scope, users: ['alice'] }))
  expect(get).not.toHaveBeenCalled()
  enter('models')
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/data/', {
      params: {
        start_timestamp: 1790035200,
        end_timestamp: 1790121600,
        default_time: 'hour',
        username: 'alice',
      },
    })
  )
  const model = await screen.findByRole('group', {
    name: 'Model Call Analytics',
  })
  expect(
    within(model).getByRole('button', { name: 'Distribution' })
  ).toBeVisible()
  expect(within(model).getByRole('button', { name: 'Ranking' })).toBeVisible()
  expect(within(model).queryByRole('button', { name: 'Trend' })).toBeNull()
  enter('flow')
  await screen.findByRole('tab', { name: 'By requests' })
  expect(
    screen.getAllByRole('region', { name: 'Financial summary' })
  ).toHaveLength(1)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Hide sensitive data' }))
  expect(
    screen.getByRole('button', { name: 'Show sensitive data' })
  ).toBeVisible()
  expect(get).toHaveBeenCalledWith('/api/data/flow', {
    params: {
      start_timestamp: 1790035200,
      end_timestamp: 1790121600,
      default_time: 'hour',
      username: 'alice',
    },
  })
  expect(get.mock.calls.some(([url]) => String(url).includes('origins'))).toBe(
    false
  )
  view.unmount()
  expect(disconnect).toHaveBeenCalled()
})

it('uses the dashboard absolute range for user analytics and filters a single username without another time picker', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({
      data: {
        success: true,
        data: [row, { ...row, username: 'bob', user_id: 3, quota: 900000 }],
      },
    })
  const current = { ...scope, users: ['alice'] }
  const view = render(tree(current))
  enter('users')
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/data/users', {
      params: { start_timestamp: 1790035200, end_timestamp: 1790121600 },
    })
  )
  const chart = await screen.findByLabelText('Rendered bar chart')
  expect(chart.textContent).toContain('alice')
  expect(chart.textContent).not.toContain('bob')
  expect(screen.queryByRole('tab', { name: '7 Days' })).toBeNull()
  expect(screen.queryByRole('region', { name: 'Financial summary' })).toBeNull()
  view.rerender(
    tree({
      ...current,
      from: scope.from + 3600000,
      to: scope.to + 3600000,
      users: ['bob'],
    })
  )
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/data/users', {
      params: { start_timestamp: 1790038800, end_timestamp: 1790125200 },
    })
  )
  await waitFor(() =>
    expect(screen.getByLabelText('Rendered bar chart').textContent).toContain(
      'bob'
    )
  )
  expect(screen.getByLabelText('Rendered bar chart').textContent).not.toContain(
    'alice'
  )
})

it.each([
  { users: ['alice', 'bob'] },
  { models: ['deepseek-flash'] },
  { groups: ['default'] },
  { channels: [2] },
  { nodes: ['node-home'] },
  { to: scope.from },
])(
  'does not silently drop an unsupported scope or issue report queries: %j',
  async (selection) => {
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValue({ data: { success: true, data: [] } })
    render(tree({ ...scope, ...selection }))
    for (const id of ['models', 'users', 'flow', 'origins']) enter(id)
    expect(await screen.findAllByText('Unavailable')).toHaveLength(3)
    expect(get).not.toHaveBeenCalled()
  }
)

it('retains the flow stage controls under a channel filter and queries the matching key history after enabling that stage', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [] } })
  render(tree({ ...scope, channels: [2] }))
  enter('flow')
  const stage = await screen.findByRole('button', { name: 'Channel Key' })
  expect(get).not.toHaveBeenCalled()
  expect(
    screen.getByText(
      'These reports support all users or one user. Clear the other dashboard filters to view them.'
    )
  ).toBeVisible()
  await userEvent.setup().click(stage)
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      '/api/data/flow',
      expect.objectContaining({
        params: expect.objectContaining({
          include_channel_keys: 1,
          channels: [2],
          start_timestamp: 1790035200,
          end_timestamp: 1790121599,
        }),
        paramsSerializer: { indexes: null },
      })
    )
  )
  expect(
    screen.queryByText(
      'These reports support all users or one user. Clear the other dashboard filters to view them.'
    )
  ).toBeNull()
})

it('preserves report controls after scrolling away and removes analytics when editing or losing administrator access', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [row] } })
  const view = render(tree())
  enter('users')
  await screen.findByLabelText('Rendered bar chart')
  await userEvent
    .setup()
    .click(screen.getByRole('tab', { name: 'Gross profit' }))
  enter('users', false)
  get.mockClear()
  view.rerender(tree())
  expect(get).not.toHaveBeenCalled()
  expect(screen.getByRole('tab', { name: 'Gross profit' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  expect(screen.getByLabelText('Rendered bar chart')).toBeVisible()
  enter('users')
  expect(screen.getByRole('tab', { name: 'Gross profit' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  view.rerender(tree({ ...scope, editing: true }))
  expect(screen.queryByRole('region', { name: 'User Analytics' })).toBeNull()
  act(() =>
    useAuthStore.getState().auth.setUser({ id: 2, username: 'member', role: 1 })
  )
  view.rerender(tree())
  expect(screen.queryByRole('region', { name: 'User Analytics' })).toBeNull()
})

it('shows a retryable user-report failure instead of rendering zero after hiding the repeated financial summary', async () => {
  const get = vi.spyOn(api, 'get').mockRejectedValue(new Error('Unavailable'))
  render(tree())
  enter('users')
  const retry = await screen.findByRole('button', { name: 'Retry' })
  expect(screen.queryByLabelText('Rendered bar chart')).toBeNull()
  get.mockResolvedValue({ data: { success: true, data: [] } })
  await userEvent.setup().click(retry)
  await waitFor(() =>
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
  )
})
