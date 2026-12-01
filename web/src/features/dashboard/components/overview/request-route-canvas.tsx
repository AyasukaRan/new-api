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
  Handle,
  Position,
  useNodesState,
  type Connection,
  type Node as FlowNode,
  type NodeProps,
} from '@xyflow/react'
import { Globe2, Info, Network, Server } from 'lucide-react'
import { nanoid } from 'nanoid'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Canvas } from '@/components/ai-elements/canvas'
import {
  Node,
  NodeDescription,
  NodeHeader,
  NodeTitle,
} from '@/components/ai-elements/node'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import type {
  RequestOriginTopology,
  RequestOriginTopologyEdge,
} from '../../lib/request-origin-topology'
import {
  buildRequestRouteGraph,
  type RequestRouteNode,
} from '../../lib/request-route-graph'

import '@/styles/request-route-canvas.css'

function RequestRouteCard(props: NodeProps<RequestRouteNode>) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  let Icon = Globe2
  let kind = t('Request ingress')
  if (props.data.kind === 'relay') {
    Icon = Network
    kind = t('Configured forwarding')
  }
  if (props.data.kind === 'processor') {
    Icon = Server
    kind = t('Processing node')
  }
  return (
    <Node
      handles={{
        target: props.data.kind !== 'source',
        source: true,
        connectable: props.isConnectable,
      }}
      className={cn(
        'request-route-card w-60 rounded-xl shadow-sm',
        props.selected && 'border-primary ring-primary/30 ring-2'
      )}
      data-route-node-id={props.id}
      data-route-node-kind={props.data.kind}
      title={[kind, props.data.label, props.data.detail]
        .filter(Boolean)
        .join(' · ')}
    >
      <NodeHeader className='border-0 bg-transparent'>
        <div className='text-muted-foreground mb-2 flex items-center gap-1.5 text-[11px]'>
          <Icon className='size-3.5 shrink-0' aria-hidden='true' />
          <span>{kind}</span>
          {props.data.count !== undefined && (
            <span
              className='text-foreground ml-auto font-mono tabular-nums'
              title={t('{{count}} request records', {
                count: props.data.count,
              })}
            >
              {formatNumber(props.data.count, locale)}
            </span>
          )}
        </div>
        <NodeTitle
          className={cn(
            'truncate text-sm',
            props.data.kind === 'source' && 'font-mono'
          )}
        >
          {props.data.label || t('Unnamed node')}
        </NodeTitle>
        {props.data.detail && (
          <NodeDescription
            className={cn(
              'mt-1 truncate text-xs',
              props.data.kind !== 'source' && 'font-mono'
            )}
          >
            {props.data.detail}
          </NodeDescription>
        )}
      </NodeHeader>
      {props.data.kind === 'processor' && (
        <>
          <Handle
            id='sync-out'
            type='source'
            position={Position.Right}
            style={{ top: '70%' }}
            isConnectable={props.isConnectable}
          />
          <Handle
            id='sync-in'
            type='target'
            position={Position.Right}
            style={{ top: '30%' }}
            isConnectable={props.isConnectable}
          />
        </>
      )}
    </Node>
  )
}

const nodeTypes = { requestRoute: RequestRouteCard }

export function RequestRouteCanvas(props: {
  topology: RequestOriginTopology
  readOnly?: boolean
  onTopologyChange: (topology: RequestOriginTopology) => void
}) {
  const { t, i18n } = useTranslation()
  const language = i18n.resolvedLanguage || i18n.language
  const [connectionKind, setConnectionKind] =
    useState<RequestOriginTopologyEdge['kind']>('forward')
  const [selectedId, setSelectedId] = useState<string>()
  const graph = useMemo(
    () =>
      buildRequestRouteGraph({
        points: [],
        destinations: [],
        routes: [],
        topology: props.topology,
        language,
      }),
    [props.topology, language]
  )
  const [nodes, setNodes, onNodesChange] = useNodesState<FlowNode>(graph.nodes)
  useEffect(() => {
    setNodes((previous) =>
      graph.nodes.map((node) => {
        const current = previous.find((entry) => entry.id === node.id)
        return {
          ...current,
          ...node,
          position: current?.dragging ? current.position : node.position,
          dragging: current?.dragging,
          selected: node.id === selectedId,
        }
      })
    )
  }, [graph.nodes, selectedId, setNodes])
  const highlighted = useMemo(() => {
    if (!selectedId) {
      return undefined
    }
    const nodeIds = new Set([selectedId])
    const edgeIds = new Set<string>()
    const traffic = graph.edges.filter(
      (edge) => edge.data?.kind === 'request' || edge.data?.kind === 'forward'
    )
    for (const direction of ['source', 'target'] as const) {
      const visited = new Set<string>()
      const pending = [selectedId]
      while (pending.length) {
        const id = pending.pop()
        if (!id || visited.has(id)) {
          continue
        }
        visited.add(id)
        for (const edge of traffic) {
          if (edge[direction] !== id) {
            continue
          }
          const next = direction === 'source' ? edge.target : edge.source
          nodeIds.add(next)
          edgeIds.add(edge.id)
          pending.push(next)
        }
      }
    }
    return { nodes: nodeIds, edges: edgeIds }
  }, [graph.edges, selectedId])
  const edges = graph.edges.map((edge) => {
    const kind = edge.data?.kind
    const sync = kind === 'config_sync' || kind === 'usage_sync'
    let label = edge.data?.label || undefined
    if (!label && kind === 'config_sync') {
      label = t('Configuration sync')
    }
    if (!label && kind === 'usage_sync') {
      label = t('Logs and usage sync')
    }
    return {
      ...edge,
      label,
      className: `request-route-edge request-route-edge-${kind}`,
      style: {
        ...edge.style,
        opacity:
          !highlighted || highlighted.edges.has(edge.id) || sync ? 1 : 0.15,
      },
      labelStyle: { fill: 'var(--foreground)', fontSize: 11 },
      labelBgStyle: { fill: 'var(--card)', fillOpacity: 0.95 },
      labelBgPadding: [6, 4] as [number, number],
      labelBgBorderRadius: 5,
    }
  })
  const validConnection = (connection: {
    source: string | null
    target: string | null
  }) => {
    if (
      props.readOnly ||
      props.topology.edges.length >= 96 ||
      !connection.source ||
      !connection.target ||
      connection.source === connection.target
    ) {
      return false
    }
    const source = graph.nodes.find((node) => node.id === connection.source)
      ?.data.topologyId
    const target = graph.nodes.find((node) => node.id === connection.target)
      ?.data.topologyId
    return Boolean(
      source &&
      target &&
      !props.topology.edges.some(
        (edge) =>
          edge.source === source &&
          edge.target === target &&
          edge.kind === connectionKind
      )
    )
  }
  const connect = (connection: Connection) => {
    if (!validConnection(connection)) {
      return
    }
    const source = graph.nodes.find((node) => node.id === connection.source)
      ?.data.topologyId
    const target = graph.nodes.find((node) => node.id === connection.target)
      ?.data.topologyId
    if (!source || !target) {
      return
    }
    props.onTopologyChange({
      ...props.topology,
      edges: [
        ...props.topology.edges,
        { id: nanoid(12), source, target, kind: connectionKind, label: '' },
      ],
    })
  }
  return (
    <div className='request-route-board' data-request-route-canvas>
      <div className='flex flex-wrap items-center justify-between gap-3 border-b px-4 py-3'>
        <div className='text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs'>
          <span className='inline-flex items-center gap-1.5'>
            <span className='request-route-key' />
            {t('Configured forwarding')}
          </span>
          <span className='inline-flex items-center gap-1.5'>
            <span className='request-route-key request-route-key-config' />
            {t('Configuration sync')}
          </span>
          <span className='inline-flex items-center gap-1.5'>
            <span className='request-route-key request-route-key-usage' />
            {t('Logs and usage sync')}
          </span>
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  variant='ghost'
                  size='icon'
                  className='size-6'
                  aria-label={t('Configured forwarding')}
                />
              }
            >
              <Info className='size-3.5' />
            </TooltipTrigger>
            <TooltipContent className='max-w-xs flex-col items-start'>
              <span>
                {t(
                  'Configured links do not represent measured traffic or live sync status.'
                )}
              </span>
            </TooltipContent>
          </Tooltip>
        </div>
        <div className='flex items-center gap-3'>
          <NativeSelect
            size='sm'
            aria-label={t('Connection type')}
            disabled={props.readOnly}
            value={connectionKind}
            onChange={(event) => {
              const value = event.target.value
              if (
                value === 'forward' ||
                value === 'config_sync' ||
                value === 'usage_sync'
              ) {
                setConnectionKind(value)
              }
            }}
          >
            <NativeSelectOption value='forward'>
              {t('Configured forwarding')}
            </NativeSelectOption>
            <NativeSelectOption value='config_sync'>
              {t('Configuration sync')}
            </NativeSelectOption>
            <NativeSelectOption value='usage_sync'>
              {t('Logs and usage sync')}
            </NativeSelectOption>
          </NativeSelect>
        </div>
      </div>
      <div className='h-[55vh] min-h-80 min-w-0' data-route-canvas-surface>
        <Canvas
          nodes={nodes.map((node) => ({
            ...node,
            connectable: !props.readOnly && Boolean(node.data.topologyId),
            draggable: !props.readOnly,
            style: {
              ...node.style,
              opacity:
                !highlighted ||
                highlighted.nodes.has(node.id) ||
                node.data.kind === 'processor'
                  ? 1
                  : 0.35,
            },
          }))}
          edges={edges}
          nodeTypes={nodeTypes}
          onNodesChange={onNodesChange}
          onNodeClick={(_, node) =>
            setSelectedId((current) =>
              current === node.id ? undefined : node.id
            )
          }
          onPaneClick={() => setSelectedId(undefined)}
          onNodeDragStop={(_, node) => {
            if (props.readOnly) return
            const topologyId = graph.nodes.find((entry) => entry.id === node.id)
              ?.data.topologyId
            if (topologyId) {
              props.onTopologyChange({
                ...props.topology,
                nodes: props.topology.nodes.map((entry) =>
                  entry.id === topologyId
                    ? { ...entry, position: node.position }
                    : entry
                ),
              })
            }
          }}
          onConnect={connect}
          isValidConnection={validConnection}
          nodesConnectable={!props.readOnly}
          nodesDraggable={!props.readOnly}
          panOnDrag
          panOnScroll={false}
          selectionOnDrag={false}
          zoomOnScroll
          minZoom={0.2}
          maxZoom={2}
          fitViewOptions={{ padding: 0.15, maxZoom: 1 }}
          deleteKeyCode={null}
          ariaLabelConfig={{
            'controls.zoomIn.ariaLabel': t('Zoom in'),
            'controls.zoomOut.ariaLabel': t('Zoom out'),
            'controls.fitView.ariaLabel': t('Fit view'),
            'controls.interactive.ariaLabel': t('Toggle interactivity'),
          }}
        />
      </div>
    </div>
  )
}
