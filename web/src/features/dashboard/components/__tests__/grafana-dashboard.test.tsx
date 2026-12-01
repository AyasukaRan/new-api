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
import { act, cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { ThemeProvider, useTheme } from '@/context/theme-provider'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { GrafanaDashboard } from '../grafana-dashboard'

let client: QueryClient
const url = '/grafana/d/new-api-gateway/gateway'
const lightUrl = `${url}?theme=light`
function sessionResponse() {
  return {
    data: {
      success: true,
      data: { url, expires_at: Math.floor(Date.now() / 1000) + 900 },
    },
  }
}
function renderDashboard() {
  return render(
    <QueryClientProvider client={client}>
      <GrafanaDashboard />
    </QueryClientProvider>
  )
}
beforeEach(() => {
  window.localStorage.removeItem('grafana-test-theme')
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
})
afterEach(() => {
  cleanup()
  window.localStorage.removeItem('grafana-test-theme')
  client.clear()
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

it('waits for the administrator session before embedding the fixed same-origin URL without credentials', async () => {
  let finish: (value: ReturnType<typeof sessionResponse>) => void = () =>
    undefined
  const post = vi.spyOn(api, 'post').mockImplementation(
    () =>
      new Promise((resolve) => {
        finish = resolve
      })
  )
  renderDashboard()
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
  await act(async () => finish(sessionResponse()))
  expect(await screen.findByTitle('Grafana')).toHaveAttribute('src', lightUrl)
  expect(post).toHaveBeenCalledWith(
    '/api/dashboard/grafana/session',
    {},
    { signal: expect.any(AbortSignal) }
  )
  expect(screen.getByRole('link', { name: 'Open in new tab' })).toHaveAttribute(
    'href',
    lightUrl
  )
})

function ThemeToggle() {
  const { setTheme } = useTheme()
  return (
    <button type='button' onClick={() => setTheme('dark')}>
      Dark theme
    </button>
  )
}

it('follows the site theme for the embedded dashboard and its link without issuing another session', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue(sessionResponse())
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider defaultTheme='light' storageKey='grafana-test-theme'>
        <ThemeToggle />
        <GrafanaDashboard />
      </ThemeProvider>
    </QueryClientProvider>
  )
  const frame = await screen.findByTitle('Grafana')
  expect(frame).toHaveAttribute('src', lightUrl)
  await userEvent.click(screen.getByRole('button', { name: 'Dark theme' }))
  expect(frame).toHaveAttribute('src', `${url}?theme=dark`)
  expect(screen.getByRole('link', { name: 'Open in new tab' })).toHaveAttribute(
    'href',
    `${url}?theme=dark`
  )
  expect(post).toHaveBeenCalledTimes(1)
})

it('does not create a Grafana session or embed for a regular user, and removes an admin frame on role downgrade', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue(sessionResponse())
  useAuthStore
    .getState()
    .auth.setUser({ id: 2, username: 'alice', role: ROLE.USER })
  renderDashboard()
  expect(post).not.toHaveBeenCalled()
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  )
  expect(await screen.findByTitle('Grafana')).toBeInTheDocument()
  post.mockClear()
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'admin', role: ROLE.USER })
  )
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
  expect(post).not.toHaveBeenCalled()
})

it('shows an inline retry after a rejected session and only embeds after a successful retry', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockRejectedValueOnce(new Error('Unavailable'))
    .mockResolvedValue(sessionResponse())
  renderDashboard()
  expect(
    await screen.findByText('Failed to load dashboard')
  ).toBeInTheDocument()
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(await screen.findByTitle('Grafana')).toBeInTheDocument()
  expect(post).toHaveBeenCalledTimes(2)
})

it.each([
  { url: 'https://example.com/grafana', expires_at: 9_999_999_999 },
  { url, expires_at: 1 },
])('does not embed a changed URL or expired session (%j)', async (data) => {
  vi.spyOn(api, 'post').mockResolvedValue({ data: { success: true, data } })
  renderDashboard()
  expect(
    await screen.findByText('Failed to load dashboard')
  ).toBeInTheDocument()
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
})

it('renews the session every five minutes without reloading the iframe and hides it when renewal fails', async () => {
  vi.useFakeTimers()
  const post = vi
    .spyOn(api, 'post')
    .mockImplementation(async () => sessionResponse())
  await act(async () => {
    renderDashboard()
  })
  await act(() => vi.advanceTimersByTimeAsync(1))
  const frame = screen.getByTitle('Grafana')
  expect(post).toHaveBeenCalledTimes(1)
  await act(() => vi.advanceTimersByTimeAsync(5 * 60 * 1000))
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(post).toHaveBeenCalledTimes(2)
  expect(screen.getByTitle('Grafana')).toBe(frame)
  post.mockRejectedValueOnce(new Error('Session expired'))
  await act(() => vi.advanceTimersByTimeAsync(5 * 60 * 1000))
  await act(() => vi.advanceTimersByTimeAsync(1))
  expect(post).toHaveBeenCalledTimes(3)
  expect(screen.queryByTitle('Grafana')).not.toBeInTheDocument()
  expect(screen.getByText('Failed to load dashboard')).toBeInTheDocument()
})
