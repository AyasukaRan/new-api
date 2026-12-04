import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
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

it('keeps only deferred Flow and Map below native panels without requesting the removed reports', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [row] } })
  const view = render(tree({ ...scope, users: ['alice'] }))
  expect(get).not.toHaveBeenCalled()
  expect(
    screen.queryByRole('region', { name: 'Model Call Analytics' })
  ).toBeNull()
  expect(screen.queryByRole('region', { name: 'User Analytics' })).toBeNull()
  enter('flow')
  await screen.findByRole('tab', { name: 'By requests' })
  expect(screen.queryByRole('region', { name: 'Financial summary' })).toBeNull()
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
  expect(get.mock.calls.every(([url]) => url === '/api/data/flow')).toBe(true)
  view.unmount()
  expect(disconnect).toHaveBeenCalled()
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
    for (const id of ['flow', 'origins']) enter(id)
    expect(await screen.findAllByText('Unavailable')).toHaveLength(1)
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

it('preserves Flow controls after scrolling away and removes the remaining sections when editing or losing administrator access', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: [row] } })
  const view = render(tree())
  enter('flow')
  const tokens = await screen.findByRole('tab', { name: 'By tokens' })
  await userEvent.setup().click(tokens)
  enter('flow', false)
  get.mockClear()
  view.rerender(tree())
  expect(get).not.toHaveBeenCalled()
  expect(screen.getByRole('tab', { name: 'By tokens' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  enter('flow')
  expect(screen.getByRole('tab', { name: 'By tokens' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  view.rerender(tree({ ...scope, editing: true }))
  expect(screen.queryByRole('region', { name: 'Flow' })).toBeNull()
  act(() =>
    useAuthStore.getState().auth.setUser({ id: 2, username: 'member', role: 1 })
  )
  view.rerender(tree())
  expect(screen.queryByRole('region', { name: 'Flow' })).toBeNull()
})
