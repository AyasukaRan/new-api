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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { useSidebarView } from '@/hooks/use-sidebar-view'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as DashboardRoute } from '@/routes/_authenticated/dashboard/$section'
import { useAuthStore } from '@/stores/auth-store'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { Dashboard } from '..'

// Canvas rendering belongs to the chart library, not the dashboard's role or scope contract.
vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

let client: QueryClient
let requests: string[]

function DashboardWithNavigation() {
  const sidebar = useSidebarView()
  return (
    <>
      <nav aria-label='Console navigation'>
        {sidebar.navGroups
          .flatMap((group) => group.items)
          .map((item) => (
            <span key={item.title}>{item.title}</span>
          ))}
      </nav>
      <Outlet />
    </>
  )
}

async function renderDashboard(section: string) {
  const root = createRootRoute({ component: DashboardWithNavigation })
  const authenticated = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const dashboard = createRoute({
    getParentRoute: () => authenticated,
    path: '/dashboard/$section',
    beforeLoad: DashboardRoute.options.beforeLoad as (context: {
      params: { section: string }
    }) => void,
    component: Dashboard,
  })
  const router = createRouter({
    routeTree: root.addChildren([authenticated.addChildren([dashboard])]),
    history: createMemoryHistory({ initialEntries: [`/dashboard/${section}`] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await act(() => router.load())
  return router
}

beforeEach(() => {
  localStorage.clear()
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
  useAuthStore.getState().auth.setUser({
    id: 2,
    username: 'alice',
    role: ROLE.USER,
    quota: 1000,
    used_quota: 100,
    request_count: 2,
  })
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['status'], {
    SidebarModulesAdmin: '',
    api_info_enabled: false,
    announcements_enabled: false,
    faq_enabled: false,
    uptime_kuma_enabled: false,
  })
  requests = []
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        url: '/grafana/d/new-api-gateway/gateway',
        expires_at: Math.floor(Date.now() / 1000) + 900,
      },
    },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    requests.push(url)
    const params = config?.params as
      | { username?: string; start_timestamp?: number }
      | undefined
    if (url.endsWith('/self')) {
      expect(params?.username).toBeUndefined()
    }
    switch (url) {
      case '/api/token/?p=1&size=10':
        return {
          data: {
            success: true,
            data: { items: [{ id: 1, name: 'App', key: 'masked', status: 1 }] },
          },
        }
      case '/api/user/models':
        return { data: { success: true, data: ['deepseek-flash'] } }
      case '/api/subscription/self':
        return {
          data: {
            success: true,
            data: { subscriptions: [], all_subscriptions: [] },
          },
        }
      case '/api/user/self':
        return {
          data: { success: true, data: useAuthStore.getState().auth.user },
        }
      case '/api/user/self/dashboards':
        return {
          data: {
            success: true,
            data: {
              revision: 1,
              config: {
                version: 1,
                active: 'operations',
                boards: [
                  {
                    id: 'operations',
                    name: 'Operations',
                    time: { range: '24h', granularity: 'hour', refresh: 0 },
                    panels: [],
                  },
                ],
              },
            },
          },
        }
      case '/api/data/':
      case '/api/data/self':
        return {
          data: {
            success: true,
            data: [
              {
                model_name: 'deepseek-flash',
                created_at:
                  Math.ceil(Number(params?.start_timestamp) / 3600) * 3600,
                count: 2,
                token_used: 1250,
                quota: 100,
                cache_read_tokens: 1000,
                cache_creation_tokens: 0,
              },
            ],
          },
        }
      case '/api/data/sources':
      case '/api/data/sources/self':
      case '/api/data/flow':
      case '/api/data/flow/self':
      case '/api/option/model_pricing/issues':
        return { data: { success: true, data: [] } }
      case '/api/data/origins':
      case '/api/data/origins/self':
        return {
          data: {
            success: true,
            data: {
              points: [],
              total: 0,
              located: 0,
              unmapped: 0,
              private: 0,
              invalid: 0,
              truncated: false,
              sample_start: 0,
              cursor: '',
              geoip_available: false,
              geoip_updated_at: 0,
            },
          },
        }
      case '/api/data/origins/stream':
        return { data: new ReadableStream() }
      case '/api/data/origins/topology':
        return {
          data: {
            success: true,
            data: { topology: { nodes: [], edges: [] }, writable: false },
          },
        }
      case '/api/data/perf-metrics/summary':
        return {
          data: {
            success: true,
            data: {
              summary: null,
              models: [],
              diagnostics: {
                hours: [],
                models: [],
                total: {
                  request_count: 0,
                  success_count: 0,
                  avg_ttft_ms: null,
                  avg_latency_ms: 0,
                  avg_tps: 0,
                },
              },
            },
          },
        }
      default:
        throw new Error(`Unexpected dashboard request: ${url}`)
    }
  })
})

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
  localStorage.clear()
  vi.restoreAllMocks()
})

it('combines personal model, cache and flow analysis in Overview without a separate dashboard navigation entry', async () => {
  await renderDashboard('overview')
  expect(
    await screen.findByRole('heading', { name: 'Overview' })
  ).toBeInTheDocument()
  expect(
    await screen.findByRole('heading', { name: 'Model Call Analytics' })
  ).toBeInTheDocument()
  expect(
    await screen.findByRole('heading', { name: 'Cost efficiency' })
  ).toBeInTheDocument()
  expect(
    await screen.findByRole('heading', { name: 'Flow' })
  ).toBeInTheDocument()
  await waitFor(() =>
    expect(requests).toEqual(
      expect.arrayContaining([
        '/api/data/self',
        '/api/data/sources/self',
        '/api/data/flow/self',
        '/api/data/origins/self',
      ])
    )
  )
  expect(requests).not.toContain('/api/data/')
  expect(requests).not.toContain('/api/data/users')
  expect(api.post).not.toHaveBeenCalled()
  const navigation = within(
    screen.getByRole('navigation', { name: 'Console navigation' })
  )
  expect(navigation.getByText('Overview')).toBeInTheDocument()
  expect(navigation.queryByText('Dashboard')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'My dashboards' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('region', { name: 'Financial summary' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('tab', { name: 'Upstream cost' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('heading', { name: 'My usage trends' })
  ).not.toBeInTheDocument()
})

it.each(['custom', 'models', 'flow', 'users'])(
  'redirects a regular user opening the old %s URL to Overview',
  async (section) => {
    const router = await renderDashboard(section)
    await waitFor(() =>
      expect(router.state.location.pathname).toBe('/dashboard/overview')
    )
    expect(
      await screen.findByRole('heading', { name: 'Overview' })
    ).toBeInTheDocument()
    expect(requests).not.toContain('/api/data/')
    expect(requests).not.toContain('/api/data/flow')
    expect(requests).not.toContain('/api/data/users')
    expect(
      screen.queryByRole('button', { name: 'My dashboards' })
    ).not.toBeInTheDocument()
  }
)

it('keeps administrator dashboard actions inside the Overview page layout', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  await renderDashboard('overview')
  expect(
    await screen.findByRole('heading', { name: 'Overview' })
  ).toBeInTheDocument()
  expect(
    within(screen.getByRole('main')).getByRole('button', {
      name: 'My dashboards',
    })
  ).toBeInTheDocument()
})

it('returns from the administrator editor to personal analytics when the session becomes a regular user', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  await renderDashboard('overview')
  await userEvent.click(
    await screen.findByRole('button', { name: 'My dashboards' })
  )
  await userEvent.click(
    await screen.findByRole('button', { name: 'Edit dashboard' })
  )
  expect(
    await screen.findByRole('button', { name: 'New dashboard' })
  ).toBeInTheDocument()
  const requestBoundary = requests.length

  await act(async () => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'alice',
      role: ROLE.USER,
      quota: 1000,
      used_quota: 100,
      request_count: 2,
    })
  })

  expect(
    await screen.findByRole('heading', { name: 'Overview' })
  ).toBeInTheDocument()
  expect(
    await screen.findByRole('heading', { name: 'Model Call Analytics' })
  ).toBeInTheDocument()
  await waitFor(() =>
    expect(requests.slice(requestBoundary)).toContain('/api/data/flow/self')
  )
  expect(requests.slice(requestBoundary)).toContain('/api/data/self')
  expect(requests.slice(requestBoundary)).not.toContain('/api/data/')
  expect(requests.slice(requestBoundary)).not.toContain('/api/dashboard/live')
  expect(requests.slice(requestBoundary)).not.toContain(
    '/api/user/self/dashboards'
  )
  expect(
    screen.queryByRole('button', { name: 'My dashboards' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'New dashboard' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('region', { name: 'Financial summary' })
  ).not.toBeInTheDocument()
})

it('keeps the administrator saved dashboards accessible from Overview after analytics navigation is unified', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  const router = await renderDashboard('overview')
  const navigation = within(
    screen.getByRole('navigation', { name: 'Console navigation' })
  )
  expect(navigation.getByText('Dashboard')).toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'My dashboards' })
  ).toBeInTheDocument()
  // The retained administrator diagnostics can read aggregate finance;
  // the account summary still uses the current user's usage endpoint.
  await waitFor(() => expect(requests).toContain('/api/data/self'))
  await userEvent.click(screen.getByRole('button', { name: 'My dashboards' }))
  expect(
    await screen.findByRole('button', { name: 'Edit dashboard' })
  ).toBeInTheDocument()
  expect(requests).toContain('/api/user/self/dashboards')
  expect(router.state.location.pathname).toBe('/dashboard/overview')
  expect(requests).not.toContain('/api/data/users')
  expect(requests).not.toContain('/api/data/flow')
  await userEvent.click(
    screen.getByRole('button', { name: 'Built-in dashboard' })
  )
  expect(
    await screen.findByRole('heading', { name: 'Overview' })
  ).toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'My dashboards' })
  ).toBeInTheDocument()
})
