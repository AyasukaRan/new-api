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
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { RequestIngressSection } from '../request-ingress-section'

const clients: QueryClient[] = []
function Fixture(props: { value: string }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <RequestIngressSection value={props.value} />
      </SettingsPageProvider>
    </>
  )
}
function renderEditor(value = '{}') {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  clients.push(client)
  return render(
    <QueryClientProvider client={client}>
      <Fixture value={value} />
    </QueryClientProvider>
  )
}
beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})
afterEach(() => {
  cleanup()
  clients.splice(0).forEach((client) => client.clear())
  vi.restoreAllMocks()
})

test('adds a Host label, preserves explicit ports, and saves via the existing option API', async () => {
  const user = userEvent.setup()
  renderEditor()
  expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Add Host' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Ingress Host' }),
    'api.example.com:8079'
  )
  await user.type(
    screen.getByRole('textbox', { name: 'Display Name' }),
    'Home API'
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'RequestIngressHostNames',
      value: '{"api.example.com:8079":"Home API"}',
    })
  )
})

test('rejects duplicate Hosts and URLs instead of silently replacing a name', async () => {
  const user = userEvent.setup()
  renderEditor('{"api.example.com":"First"}')
  await user.click(screen.getByRole('button', { name: 'Add Host' }))
  const hosts = screen.getAllByRole('textbox', { name: 'Ingress Host' })
  await user.type(hosts[1], 'API.EXAMPLE.COM.')
  await user.type(
    screen.getAllByRole('textbox', { name: 'Display Name' })[1],
    'Second'
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  expect(
    await screen.findByText('Each Host can only have one display name')
  ).toBeVisible()
  expect(api.put).not.toHaveBeenCalled()
  await user.clear(hosts[1])
  await user.type(hosts[1], 'https://other.example.com/v1')
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  expect(
    await screen.findByText('Invalid request ingress Host names')
  ).toBeVisible()
  expect(api.put).not.toHaveBeenCalled()
})

test('keeps failed edits and allows resetting to the saved names', async () => {
  vi.mocked(api.put).mockResolvedValue({
    data: { success: false, message: 'Setting rejected' },
  })
  const user = userEvent.setup()
  renderEditor('{"api.example.com":"Saved"}')
  const name = screen.getByRole('textbox', { name: 'Display Name' })
  await user.clear(name)
  await user.type(name, 'Draft')
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save Changes' })
    ).not.toBeDisabled()
  )
  expect(name).toHaveValue('Draft')
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(screen.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Saved'
  )
})

test('removes the final label by saving an empty map', async () => {
  const user = userEvent.setup()
  renderEditor('{"[2001:db8::1]:8079":"IPv6 API"}')
  await user.click(screen.getByRole('button', { name: 'Remove Host' }))
  expect(screen.getByText('No ingress names configured')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'RequestIngressHostNames',
      value: '{}',
    })
  )
})

test.each(['{invalid', '[]', '{"api.example.com":42}'])(
  'preserves unreadable configuration %s and disables saving',
  (value) => {
    renderEditor(value)
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Saved ingress names could not be read.'
    )
    expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
  }
)
