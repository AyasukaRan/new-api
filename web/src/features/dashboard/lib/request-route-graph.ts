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
import { MarkerType, type Edge, type Node } from '@xyflow/react'

import {
  requestOriginCityName,
  requestOriginRegionName,
} from './request-origin-names'
import type { RequestOriginTopology } from './request-origin-topology'
import type {
  RequestOriginDestination,
  RequestOriginPoint,
  RequestOriginRoute,
} from './request-origins-api'

export type RequestRouteNodeData = Record<string, unknown> & {
  kind: 'source' | 'ingress' | 'relay' | 'processor'
  label: string
  detail: string
  count?: number
  locationLabel?: string
  topologyId?: string
  sourceId?: string
  destinationId?: string
  hosts?: string[]
}

export type RequestRouteEdgeData = Record<string, unknown> & {
  kind: 'request' | 'forward' | 'config_sync' | 'usage_sync'
  count?: number
  label?: string
}

export type RequestRouteNode = Node<RequestRouteNodeData, 'requestRoute'>
export type RequestRouteEdge = Edge<RequestRouteEdgeData> & {
  pathOptions?: { offset: number }
}

export function buildRequestRouteGraph(options: {
  points: readonly RequestOriginPoint[]
  destinations: readonly RequestOriginDestination[]
  routes: readonly RequestOriginRoute[]
  topology: RequestOriginTopology
  language: string
  positions?: Record<string, { x: number; y: number }>
}): { nodes: RequestRouteNode[]; edges: RequestRouteEdge[] } {
  const nodes: RequestRouteNode[] = []
  const edges: RequestRouteEdge[] = []
  const hostNodes = new Map<string, string>()
  const destinationNodes = new Map<string, string>()
  const byKind = { ingress: 0, relay: 0, processor: 0 }
  for (const node of options.topology.nodes) {
    const index = byKind[node.kind]++
    let x = 410
    let y = index * 145
    if (node.kind === 'relay') {
      x = 710
      y = index * 145
    }
    if (node.kind === 'processor') {
      x = 820
      y = 95 + index * 290
    }
    const id = `node:${node.id}`
    nodes.push({
      id,
      type: 'requestRoute',
      position: options.positions?.[id] ?? node.position ?? { x, y },
      data: {
        kind: node.kind,
        topologyId: node.id,
        label: node.name,
        detail: node.nodeId || node.hosts.join('\n'),
        hosts: node.hosts,
      },
    })
    for (const host of node.hosts) hostNodes.set(host.trim().toLowerCase(), id)
  }
  const nodeById = new Map(nodes.map((node) => [node.id, node]))
  for (const destination of options.destinations) {
    let id = hostNodes.get(destination.host.trim().toLowerCase())
    if (!id) {
      id = `destination:${destination.destination_id}`
      const node: RequestRouteNode = {
        id,
        type: 'requestRoute',
        position: options.positions?.[id] ?? {
          x: 410,
          y: byKind.ingress++ * 145,
        },
        data: {
          kind: 'ingress',
          destinationId: destination.destination_id,
          label: destination.display_name || destination.host,
          detail: destination.host,
          hosts: [destination.host],
        },
      }
      nodes.push(node)
      nodeById.set(id, node)
    }
    destinationNodes.set(destination.destination_id, id)
    const node = nodeById.get(id)
    if (node) node.data.count = (node.data.count ?? 0) + destination.count
  }
  const sourceIds = new Set<string>()
  for (const [index, point] of options.points.entries()) {
    const id = `source:${point.location_id}`
    sourceIds.add(id)
    const location =
      requestOriginCityName(point, options.language) ||
      requestOriginRegionName(point, options.language) ||
      point.country
    nodes.push({
      id,
      type: 'requestRoute',
      position: options.positions?.[id] ?? { x: 0, y: index * 104 },
      data: {
        kind: 'source',
        sourceId: point.location_id,
        label: point.source_ip || location,
        detail: point.source_ip ? location : '',
        locationLabel: location,
        count: point.count,
      },
    })
  }
  const trafficEdges = new Map<string, RequestRouteEdge>()
  for (const route of options.routes) {
    const source = `source:${route.source_location_id}`
    const target = destinationNodes.get(route.destination_id)
    if (!sourceIds.has(source) || !target) continue
    const id = `request:${source}:${target}`
    const existing = trafficEdges.get(id)
    if (existing?.data) {
      existing.data.count = (existing.data.count ?? 0) + route.count
      continue
    }
    trafficEdges.set(id, {
      id,
      source,
      target,
      type: 'smoothstep',
      markerEnd: { type: MarkerType.ArrowClosed, color: '#45c5a5' },
      style: { stroke: '#45c5a5', strokeWidth: 1.7 },
      data: { kind: 'request', count: route.count },
    })
  }
  edges.push(...trafficEdges.values())
  for (const edge of options.topology.edges) {
    const source = `node:${edge.source}`
    const target = `node:${edge.target}`
    if (!nodeById.has(source) || !nodeById.has(target)) continue
    let color = 'var(--muted-foreground)'
    if (edge.kind === 'config_sync') color = '#b099ff'
    if (edge.kind === 'usage_sync') color = '#68a9ed'
    edges.push({
      id: `configured:${edge.id}`,
      source,
      target,
      type: 'smoothstep',
      sourceHandle:
        edge.kind !== 'forward' &&
        nodeById.get(source)?.data.kind === 'processor'
          ? 'sync-out'
          : undefined,
      targetHandle:
        edge.kind !== 'forward' &&
        nodeById.get(target)?.data.kind === 'processor'
          ? 'sync-in'
          : undefined,
      pathOptions:
        edge.kind === 'forward'
          ? undefined
          : { offset: edge.kind === 'config_sync' ? 45 : 145 },
      markerEnd: { type: MarkerType.ArrowClosed, color },
      style: {
        stroke: color,
        strokeWidth: 1.7,
        strokeDasharray: edge.kind === 'forward' ? undefined : '6 5',
      },
      data: { kind: edge.kind, label: edge.label },
    })
  }
  return { nodes, edges }
}
