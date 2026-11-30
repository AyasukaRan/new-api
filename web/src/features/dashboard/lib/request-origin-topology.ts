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
import { z } from 'zod'

import type { RequestOriginLocation } from './request-origins-api'

export interface RequestOriginTopologyNode {
  id: string
  name: string
  kind: 'ingress' | 'relay' | 'processor'
  hosts: string[]
  nodeId: string
  locationMode: 'auto' | 'manual' | 'logical'
  location?: RequestOriginLocation
  position?: { x: number; y: number }
}

export interface RequestOriginTopologyEdge {
  id: string
  source: string
  target: string
  kind: 'forward' | 'config_sync' | 'usage_sync'
  label: string
}

export interface RequestOriginTopology {
  nodes: RequestOriginTopologyNode[]
  edges: RequestOriginTopologyEdge[]
}

export const EMPTY_REQUEST_ORIGIN_TOPOLOGY: RequestOriginTopology = {
  nodes: [],
  edges: [],
}

const identifier = z.string().trim().min(1).max(128)
const host = z
  .string()
  .trim()
  .min(1)
  .max(255)
  .regex(/^[^\s/?#@]+$/)

export const requestOriginTopologySchema = z
  .object({
    nodes: z
      .array(
        z.object({
          id: identifier,
          name: z.string().trim().min(1).max(80),
          kind: z.enum(['ingress', 'relay', 'processor']),
          hosts: z.array(host).max(16),
          nodeId: z.string().trim().max(128),
          locationMode: z.enum(['auto', 'manual', 'logical']),
          position: z
            .object({
              x: z.number().finite().min(-10000).max(10000),
              y: z.number().finite().min(-10000).max(10000),
            })
            .optional(),
          location: z
            .object({
              country_code: z.string().max(2),
              country: z.string().max(80),
              region: z.string().max(80),
              city: z.string().max(80),
              latitude: z.number().finite().min(-90).max(90),
              longitude: z.number().finite().min(-180).max(180),
            })
            .optional(),
        })
      )
      .max(48),
    edges: z
      .array(
        z.object({
          id: identifier,
          source: identifier,
          target: identifier,
          kind: z.enum(['forward', 'config_sync', 'usage_sync']),
          label: z.string().trim().max(80),
        })
      )
      .max(96),
  })
  .superRefine((value, context) => {
    const nodes = new Set<string>()
    const hosts = new Set<string>()
    for (const [index, node] of value.nodes.entries()) {
      if (nodes.has(node.id)) {
        context.addIssue({
          code: 'custom',
          path: ['nodes', index, 'id'],
          message: 'Duplicate node ID',
        })
      }
      nodes.add(node.id)
      if (node.locationMode === 'manual' && !node.location) {
        context.addIssue({
          code: 'custom',
          path: ['nodes', index, 'location'],
          message: 'Enter valid coordinates',
        })
      }
      for (const host of node.hosts) {
        const normalized = host.toLowerCase()
        if (hosts.has(normalized)) {
          context.addIssue({
            code: 'custom',
            path: ['nodes', index, 'hosts'],
            message: 'A Host can belong to only one node',
          })
        }
        hosts.add(normalized)
      }
    }
    const edges = new Set<string>()
    for (const [index, edge] of value.edges.entries()) {
      if (
        edges.has(edge.id) ||
        !nodes.has(edge.source) ||
        !nodes.has(edge.target) ||
        edge.source === edge.target
      ) {
        context.addIssue({
          code: 'custom',
          path: ['edges', index],
          message: 'Choose two different existing nodes',
        })
      }
      edges.add(edge.id)
    }
  })
