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
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  cleanup,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useLayoutEffect } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { Search } from '@/components/search'
import { Button } from '@/components/ui/button'
import {
  Sidebar,
  SidebarProvider,
  SidebarTrigger,
} from '@/components/ui/sidebar'
import { SearchProvider, useSearch } from '@/context/search-provider'
import { useIsMobile } from '@/hooks/use-mobile'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

import { AppHeader } from '../components/app-header'

const widthDescriptor = Object.getOwnPropertyDescriptor(window, 'innerWidth')
const clients: QueryClient[] = []

function setViewport(width: number, coarse: boolean) {
  Object.defineProperty(window, 'innerWidth', {
    configurable: true,
    value: width,
  })
  const original = window.matchMedia
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
    ...original(query),
    matches: query.includes('max-width:')
      ? query.split(',').some((part) => {
          const maxWidth = part.match(/max-width:\s*(\d+)px/)
          return (
            maxWidth != null &&
            width <= Number(maxWidth[1]) &&
            (!part.includes('pointer: coarse') || coarse)
          )
        })
      : original(query).matches,
  }))
}

afterEach(() => {
  cleanup()
  for (const client of clients.splice(0)) client.clear()
  vi.restoreAllMocks()
  if (widthDescriptor) {
    Object.defineProperty(window, 'innerWidth', widthDescriptor)
  }
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  window.localStorage.clear()
  document.cookie = 'sidebar_state=; max-age=0; path=/'
})

it.each([
  { width: 767, coarse: false, compact: true },
  { width: 768, coarse: false, compact: false },
  { width: 844, coarse: true, compact: true },
  { width: 1023, coarse: true, compact: true },
  { width: 1024, coarse: true, compact: false },
  { width: 1280, coarse: false, compact: false },
])('uses compact=$compact at width=$width and coarse=$coarse', (viewport) => {
  setViewport(viewport.width, viewport.coarse)
  const { result } = renderHook(useIsMobile)
  expect(result.current).toBe(viewport.compact)
})

it('renders the phone navigation mode before the first layout pass', () => {
  setViewport(390, true)
  const layouts: string[] = []
  function NavigationMode() {
    const compact = useIsMobile()
    useLayoutEffect(() => {
      layouts.push(screen.getByLabelText('Navigation layout').textContent ?? '')
    }, [compact])
    return (
      <output aria-label='Navigation layout'>
        {compact ? 'compact' : 'desktop'}
      </output>
    )
  }
  render(<NavigationMode />)
  expect(layouts[0]).toBe('compact')
})

it.each([390, 844])(
  'opens a drawer at %ipx even when the desktop sidebar is fixed',
  async (width) => {
    setViewport(width, true)
    const user = userEvent.setup()
    render(
      <SidebarProvider>
        <SidebarTrigger />
        <Sidebar collapsible='none'>
          <Button>Open section</Button>
        </Sidebar>
      </SidebarProvider>
    )
    expect(
      screen.queryByRole('button', { name: 'Open section' })
    ).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Toggle Sidebar' }))
    const drawer = await screen.findByRole('dialog', { name: 'Sidebar' })
    expect(
      within(drawer).getByRole('button', { name: 'Open section' })
    ).toBeVisible()
    await user.keyboard('{Escape}')
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: 'Sidebar' })
      ).not.toBeInTheDocument()
    )
  }
)

it('keeps a fixed sidebar on a fine-pointer desktop at 844px', () => {
  setViewport(844, false)
  render(
    <SidebarProvider>
      <Sidebar collapsible='none'>
        <Button>Open section</Button>
      </Sidebar>
    </SidebarProvider>
  )
  expect(screen.getByRole('button', { name: 'Open section' })).toBeVisible()
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

function SearchState() {
  const { open } = useSearch()
  return <output aria-label='Search state'>{open ? 'open' : 'closed'}</output>
}

it('keeps compact search accessible and clickable without text or keyboard decoration', async () => {
  render(
    <SearchProvider>
      <Search compact />
      <SearchState />
    </SearchProvider>
  )
  const search = screen.getByRole('button', { name: 'Search' })
  expect(search).toBeVisible()
  expect(search.textContent).toBe('')
  expect(search.querySelector('kbd')).not.toBeInTheDocument()
  await userEvent.click(search)
  expect(screen.getByLabelText('Search state')).toHaveTextContent('open')
})

it('preserves the text and keyboard hint for ordinary desktop search', () => {
  render(
    <SearchProvider>
      <Search />
    </SearchProvider>
  )
  const search = screen.getByRole('button', { name: 'Search' })
  expect(search).toHaveTextContent('Search')
  expect(search.querySelector('kbd')).toHaveTextContent('K')
})

it('uses compact search in the landscape touch header while retaining notification and account access', async () => {
  setViewport(844, true)
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'alice', role: ROLE.ADMIN })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  clients.push(client)
  client.setQueryData(STATUS_QUERY_KEY, {
    system_name: 'New API',
    SidebarModulesAdmin: '',
  })
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: '' } })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <SearchProvider>
          <SidebarProvider>
            <AppHeader showConfigDrawer={false} />
            <SearchState />
          </SidebarProvider>
        </SearchProvider>
      ),
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const header = await screen.findByRole('banner')
  const search = within(header).getByRole('button', { name: 'Search' })
  expect(search.textContent).toBe('')
  expect(search.querySelector('kbd')).not.toBeInTheDocument()
  expect(
    within(header).getByRole('button', { name: 'Notifications' })
  ).toBeVisible()
  expect(
    within(header).getByRole('button', { name: 'Change language' })
  ).toBeVisible()
  expect(within(header).getByRole('button', { name: 'A' })).toBeVisible()
  await userEvent.click(search)
  expect(screen.getByLabelText('Search state')).toHaveTextContent('open')
})
