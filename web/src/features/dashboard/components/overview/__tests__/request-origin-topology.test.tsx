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
import {
  act,
  cleanup,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { useAuthStore } from '@/stores/auth-store'
import { useRequestOriginTopologyStore } from '@/stores/request-origin-topology-store'

import { useRequestOriginTopology } from '../../../hooks/use-request-origin-topology'
import {
  requestOriginTopologySchema,
  type RequestOriginTopology,
} from '../../../lib/request-origin-topology'
import {
  isRequestOriginPoint,
  type RequestOriginPoint,
} from '../../../lib/request-origins-api'
import { buildRequestRouteGraph } from '../../../lib/request-route-graph'
import { RequestOriginTopologyEditor } from '../request-origin-topology-editor'

const topology: RequestOriginTopology = {
  nodes: [
    {
      id: 'edge',
      name: 'Public entry',
      kind: 'ingress',
      hosts: ['api.example.com'],
      nodeId: '',
      locationMode: 'logical',
    },
    {
      id: 'home',
      name: 'Home 110',
      kind: 'processor',
      hosts: [],
      nodeId: 'ran-110',
      locationMode: 'manual',
      position: { x: 800, y: 120 },
      location: {
        country_code: 'CN',
        country: '',
        region: '',
        city: '',
        latitude: 32.57,
        longitude: 110.78,
      },
    },
  ],
  edges: [
    {
      id: 'forward',
      source: 'edge',
      target: 'home',
      kind: 'forward',
      label: 'Tunnel',
    },
  ],
}

beforeEach(async () => {
  await i18next.changeLanguage('en')
  localStorage.clear()
  useRequestOriginTopologyStore.setState({ byUser: {} })
  useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 100 })
})
afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.setUser(null)
  useRequestOriginTopologyStore.setState({ byUser: {} })
})

it('rejects ambiguous hosts, invalid locations and dangling links while allowing logical nodes', () => {
  expect(requestOriginTopologySchema.safeParse(topology).success).toBe(true)
  const duplicate = structuredClone(topology)
  duplicate.nodes[1].hosts = ['API.EXAMPLE.COM']
  expect(requestOriginTopologySchema.safeParse(duplicate).success).toBe(false)
  const invalidLocation = structuredClone(topology)
  invalidLocation.nodes[1].location = {
    country_code: 'CN',
    country: '',
    region: '',
    city: '',
    latitude: 100,
    longitude: 110.78,
  }
  expect(requestOriginTopologySchema.safeParse(invalidLocation).success).toBe(
    false
  )
  const dangling = structuredClone(topology)
  dangling.edges[0].target = 'missing'
  expect(requestOriginTopologySchema.safeParse(dangling).success).toBe(false)
})

it('keeps preview preferences scoped to the current administrator', () => {
  const { result } = renderHook(() => useRequestOriginTopology())
  act(() => result.current.setTopology(topology))
  expect(result.current.topology.nodes).toHaveLength(2)
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 2, username: 'another', role: 100 })
  )
  expect(result.current.topology.nodes).toEqual([])
  act(() =>
    useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 1 })
  )
  expect(result.current.topology.nodes).toEqual([])
  act(() => result.current.setTopology({ nodes: [], edges: [] }))
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'admin', role: 100 })
  )
  expect(result.current.topology.nodes).toHaveLength(2)
})

it('applies an edited preview and removes dependent links when a node is deleted', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn()
  render(
    <RequestOriginTopologyEditor topology={topology} onChange={onChange} />
  )
  await user.click(screen.getByRole('button', { name: 'Base topology' }))
  expect(
    screen.getByText(
      'Preview settings are saved in this browser only. They do not change request routing.'
    )
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('textbox', { name: 'Node name' })
  ).not.toBeInTheDocument()
  await waitFor(() =>
    expect(
      document.querySelector('[data-request-route-canvas]')
    ).toBeInTheDocument()
  )
  await user.click(screen.getByRole('button', { name: 'Details' }))
  const names = screen.getAllByRole('textbox', { name: 'Node name' })
  await user.clear(names[1])
  await user.type(names[1], 'Hubei 110')
  await user.click(screen.getAllByRole('button', { name: 'Delete node' })[0])
  expect(
    screen.queryByRole('combobox', { name: 'Source node' })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Apply preview' }))
  await waitFor(() => expect(onChange).toHaveBeenCalledOnce())
  const saved = onChange.mock.calls[0][0] as RequestOriginTopology
  expect(saved.nodes.map((node) => node.name)).toEqual(['Hubei 110'])
  expect(saved.edges).toEqual([])
  expect(saved.nodes[0].location).toMatchObject({
    latitude: 32.57,
    longitude: 110.78,
  })
  expect(saved.nodes[0].position).toEqual({ x: 800, y: 120 })
})

it('keeps canvas configuration inside the dialog and discards changes on cancel', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn()
  render(
    <RequestOriginTopologyEditor topology={topology} onChange={onChange} />
  )
  expect(
    document.querySelector('[data-request-route-canvas]')
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Base topology' }))
  const dialog = screen.getByRole('dialog')
  await waitFor(() =>
    expect(
      dialog.querySelector('[data-request-route-canvas]')
    ).toBeInTheDocument()
  )
  expect(within(dialog).getByText('Public entry')).toBeInTheDocument()
  await user.click(within(dialog).getByRole('button', { name: 'Details' }))
  const name = within(dialog).getAllByRole('textbox', { name: 'Node name' })[0]
  await user.clear(name)
  await user.type(name, 'Unsaved entry')
  await user.click(within(dialog).getByRole('button', { name: 'Route canvas' }))
  expect(await within(dialog).findByText('Unsaved entry')).toBeInTheDocument()
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  expect(onChange).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Base topology' }))
  expect(await screen.findByText('Public entry')).toBeInTheDocument()
  expect(screen.queryByText('Unsaved entry')).not.toBeInTheDocument()
})

it('joins observed source IPs through configured ingress Hosts to processors without inventing hop usage', () => {
  const point: RequestOriginPoint = {
    source_ip: '192.0.2.4',
    location_id: 'beijing',
    count: 7,
    last_seen: 1,
    country_code: 'CN',
    country: 'China',
    region: 'Beijing',
    city: 'Beijing',
    latitude: 39.9,
    longitude: 116.4,
  }
  const graph = buildRequestRouteGraph({
    points: [point],
    destinations: [
      {
        destination_id: 'http',
        host: 'API.EXAMPLE.COM',
        display_name: '',
        status: 'unmapped',
        location_source: 'override',
        count: 3,
        last_seen: 1,
      },
      {
        destination_id: 'https',
        host: 'api.example.com',
        display_name: '',
        status: 'unmapped',
        location_source: 'override',
        count: 4,
        last_seen: 1,
      },
    ],
    routes: [
      {
        source_location_id: 'beijing',
        destination_id: 'http',
        count: 3,
        last_seen: 1,
      },
      {
        source_location_id: 'beijing',
        destination_id: 'https',
        count: 4,
        last_seen: 1,
      },
    ],
    topology,
    language: 'en',
  })
  expect(graph.nodes).toHaveLength(3)
  expect(
    graph.nodes.find((node) => node.data.kind === 'source')?.data
  ).toMatchObject({ label: '192.0.2.4', count: 7 })
  expect(
    graph.nodes.find((node) => node.data.kind === 'ingress')?.data.count
  ).toBe(7)
  const processor = graph.nodes.find((node) => node.data.kind === 'processor')
  expect(processor?.position).toEqual({ x: 800, y: 120 })
  expect(processor?.data.count).toBeUndefined()
  expect(
    graph.edges.map((edge) => [edge.source, edge.target, edge.data?.count])
  ).toEqual([
    ['source:beijing', 'node:edge', 7],
    ['node:edge', 'node:home', undefined],
  ])
  const historical = buildRequestRouteGraph({
    points: [{ ...point, source_ip: undefined }],
    destinations: [],
    routes: [],
    topology,
    language: 'en',
  })
  expect(
    historical.nodes.find((node) => node.data.kind === 'source')?.data.label
  ).toBe('Beijing')
  expect(
    isRequestOriginPoint({ ...point, source_ip: { address: '192.0.2.4' } })
  ).toBe(false)
})
