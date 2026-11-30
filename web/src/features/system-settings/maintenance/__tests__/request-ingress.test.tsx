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
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { RequestIngressSection } from '../request-ingress-section'

const clients: QueryClient[] = []
function Fixture(props: {
  value: string
  nodeNames?: string
  locationIPs?: string
}) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <RequestIngressSection
          value={props.value}
          nodeNames={props.nodeNames}
          locationIPs={props.locationIPs}
        />
      </SettingsPageProvider>
    </>
  )
}
function renderEditor(value = '{}', nodeNames = '{}', locationIPs = '{}') {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  clients.push(client)
  return render(
    <QueryClientProvider client={client}>
      <Fixture value={value} nodeNames={nodeNames} locationIPs={locationIPs} />
    </QueryClientProvider>
  )
}
beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: ['ran-110', 'RAN-110', 'edge-tokyo'] },
  })
})

test('saves a location override independently of the Host label and clears it without deleting the name', async () => {
  const user = userEvent.setup()
  renderEditor('{"api.example.com":"Home API"}')
  const input = screen.getByRole('textbox', { name: 'Location IP (optional)' })
  await user.type(input, '8.8.8.8')
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'RequestIngressHostLocationIPs',
      value: '{"api.example.com":"8.8.8.8"}',
    })
  )
  expect(api.put).toHaveBeenCalledTimes(1)
  await waitFor(() =>
    expect(
      screen.getByRole('textbox', { name: 'Location IP (optional)' })
    ).not.toBeDisabled()
  )
  await user.clear(
    screen.getByRole('textbox', { name: 'Location IP (optional)' })
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenLastCalledWith('/api/option/', {
      key: 'RequestIngressHostLocationIPs',
      value: '{}',
    })
  )
  expect(screen.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Home API'
  )
})

test('retains a location-only Host and keeps its draft when the second mapping save fails', async () => {
  const user = userEvent.setup()
  renderEditor('{}', '{}', '{"api.example.com":"8.8.8.8"}')
  expect(screen.getByRole('textbox', { name: 'Ingress Host' })).toHaveValue(
    'api.example.com'
  )
  const name = screen.getByRole('textbox', { name: 'Display Name' })
  const ip = screen.getByRole('textbox', { name: 'Location IP (optional)' })
  await user.type(name, 'New label')
  await user.clear(ip)
  await user.type(ip, '1.1.1.1')
  vi.mocked(api.put)
    .mockResolvedValueOnce({ data: { success: true } })
    .mockResolvedValueOnce({
      data: { success: false, message: 'Setting rejected' },
    })
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(2))
  expect(ip).toHaveValue('1.1.1.1')
  vi.mocked(api.put)
    .mockClear()
    .mockResolvedValue({ data: { success: true } })
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
      key: 'RequestIngressHostLocationIPs',
      value: '{"api.example.com":"1.1.1.1"}',
    })
  )
  await user.click(screen.getByRole('button', { name: 'Remove Host' }))
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenLastCalledWith('/api/option/', {
      key: 'RequestIngressHostLocationIPs',
      value: '{}',
    })
  )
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
      'Saved ingress configuration could not be read.'
    )
    expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
  }
)

test('saves a node name independently and removes its final mapping with one shared save action', async () => {
  const user = userEvent.setup()
  renderEditor('{"api.example.com":"Host name"}')
  expect(screen.getAllByRole('button', { name: 'Save Changes' })).toHaveLength(
    1
  )
  await user.click(screen.getByRole('button', { name: 'Add node' }))
  const nodes = within(
    screen.getByRole('group', { name: 'Node display names' })
  )
  await user.click(nodes.getByRole('combobox', { name: 'Node ID' }))
  await user.click(await screen.findByRole('option', { name: 'ran-110' }))
  await user.type(
    nodes.getByRole('textbox', { name: 'Display Name' }),
    'Home gateway'
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'NodeDisplayNames',
      value: '{"ran-110":"Home gateway"}',
    })
  )
  expect(api.put).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole('button', { name: 'Remove node' }))
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenLastCalledWith('/api/option/', {
      key: 'NodeDisplayNames',
      value: '{}',
    })
  )
})

test('preserves unsaved node input across a Host refetch and retries only the failed mapping', async () => {
  const user = userEvent.setup()
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  clients.push(client)
  const { rerender } = render(
    <QueryClientProvider client={client}>
      <Fixture
        value='{"api.example.com":"Host before"}'
        nodeNames='{"ran-110":"Node before"}'
      />
    </QueryClientProvider>
  )
  const hosts = within(screen.getByRole('group', { name: 'Request ingress' }))
  const nodes = within(
    screen.getByRole('group', { name: 'Node display names' })
  )
  await user.clear(hosts.getByRole('textbox', { name: 'Display Name' }))
  await user.type(
    hosts.getByRole('textbox', { name: 'Display Name' }),
    'Host after'
  )
  await user.clear(nodes.getByRole('textbox', { name: 'Display Name' }))
  await user.type(
    nodes.getByRole('textbox', { name: 'Display Name' }),
    'Node after'
  )
  vi.mocked(api.put).mockImplementation(async (_url, request) => {
    if ((request as { key: string }).key === 'RequestIngressHostNames') {
      rerender(
        <QueryClientProvider client={client}>
          <Fixture
            value='{"api.example.com":"Host after"}'
            nodeNames='{"ran-110":"Node before"}'
          />
        </QueryClientProvider>
      )
      return { data: { success: true } }
    }
    return { data: { success: false, message: 'Setting rejected' } }
  })
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save Changes' })
    ).not.toBeDisabled()
  )
  expect(nodes.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Node after'
  )
  expect(hosts.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Host after'
  )
  vi.mocked(api.put)
    .mockClear()
    .mockResolvedValue({ data: { success: true } })
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
      key: 'NodeDisplayNames',
      value: '{"ran-110":"Node after"}',
    })
  )
})

test('selects directory nodes without text input and excludes nodes already selected in another row', async () => {
  const user = userEvent.setup()
  renderEditor('{}', '{"ran-110":"Home"}')
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Add node' })).not.toBeDisabled()
  )
  await user.click(screen.getByRole('button', { name: 'Add node' }))
  const nodes = within(
    screen.getByRole('group', { name: 'Node display names' })
  )
  expect(
    nodes.queryByRole('textbox', { name: 'Node ID' })
  ).not.toBeInTheDocument()
  await user.click(nodes.getAllByRole('combobox', { name: 'Node ID' })[1])
  expect(
    screen.queryByRole('option', { name: 'ran-110' })
  ).not.toBeInTheDocument()
  expect(
    await screen.findByRole('option', { name: 'edge-tokyo' })
  ).toBeVisible()
  await user.click(screen.getByRole('option', { name: 'RAN-110' }))
  await user.type(
    nodes.getAllByRole('textbox', { name: 'Display Name' })[1],
    'Other'
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'NodeDisplayNames',
      value: '{"ran-110":"Home","RAN-110":"Other"}',
    })
  )
})

test('keeps configured offline nodes selectable when the directory does not return them', async () => {
  const user = userEvent.setup()
  renderEditor('{}', '{"offline-edge":"Old edge"}')
  const select = screen.getByRole('combobox', { name: 'Node ID' })
  expect(select).toHaveTextContent('offline-edge')
  await user.click(select)
  expect(
    await screen.findByRole('option', { name: 'offline-edge' })
  ).toBeVisible()
  await user.click(screen.getByRole('option', { name: 'edge-tokyo' }))
  await user.click(select)
  expect(screen.getByRole('option', { name: 'offline-edge' })).toBeVisible()
  await user.click(screen.getByRole('option', { name: 'offline-edge' }))
  expect(select).toHaveTextContent('offline-edge')
})

test('retries a failed node directory without clearing existing mappings', async () => {
  vi.mocked(api.get).mockResolvedValueOnce({
    data: { success: false, message: 'Directory unavailable' },
  })
  const user = userEvent.setup()
  renderEditor('{}', '{"offline-edge":"Existing name"}')
  expect(await screen.findByText('We could not load instances.')).toBeVisible()
  expect(screen.getByRole('combobox', { name: 'Node ID' })).toHaveTextContent(
    'offline-edge'
  )
  expect(screen.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Existing name'
  )
  await user.click(screen.getByRole('button', { name: 'Retry' }))
  await waitFor(() =>
    expect(
      screen.queryByText('We could not load instances.')
    ).not.toBeInTheDocument()
  )
  await user.click(screen.getByRole('combobox', { name: 'Node ID' }))
  expect(
    await screen.findByRole('option', { name: 'edge-tokyo' })
  ).toBeVisible()
})

test('disables adding node rows when the node directory and saved mappings are empty', async () => {
  vi.mocked(api.get).mockResolvedValue({ data: { success: true, data: [] } })
  renderEditor()
  await waitFor(() =>
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  )
  expect(screen.getByRole('button', { name: 'Add node' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Add Host' })).not.toBeDisabled()
})

test('preserves unreadable node mappings and disables saving both mappings', () => {
  renderEditor('{"api.example.com":"Host"}', '[]')
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Saved ingress configuration could not be read.'
  )
  expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
})

test('updates an untouched editor when refreshed options replace cached mappings', async () => {
  const client = new QueryClient()
  clients.push(client)
  const { rerender } = render(
    <QueryClientProvider client={client}>
      <Fixture value='{}' nodeNames='{"ran-110":"Cached name"}' />
    </QueryClientProvider>
  )
  expect(screen.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
    'Cached name'
  )
  rerender(
    <QueryClientProvider client={client}>
      <Fixture value='{}' nodeNames='{"ran-110":"Current name"}' />
    </QueryClientProvider>
  )
  await waitFor(() =>
    expect(screen.getByRole('textbox', { name: 'Display Name' })).toHaveValue(
      'Current name'
    )
  )
  expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
})
