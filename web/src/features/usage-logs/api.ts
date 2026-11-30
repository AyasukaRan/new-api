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

import { createParser, type EventSourceMessage } from 'eventsource-parser'

import { api, getFreshAuthHeaders, type ApiRequestConfig } from '@/lib/api'
import { withBasePath } from '@/lib/base-path'
import { createServerError } from '@/lib/server-error-message'

import type { UsageLog } from './data/schema'
import { buildQueryParams } from './lib/query-params'
import { parseTaskArtifactsResponse } from './lib/task-artifacts'
import type {
  GetLogsParams,
  GetLogsResponse,
  GetLogStatsParams,
  GetLogStatsResponse,
  GetMidjourneyLogsParams,
  GetTaskLogsParams,
  LogInputAnalysis,
  LogOtherData,
  RequestTraceResponse,
  TaskArtifactsResponse,
  UserInfo,
} from './types'

// ============================================================================
// Generic API Helpers
// ============================================================================

function buildApiPath(endpoint: string, isAdmin: boolean): string {
  return isAdmin ? endpoint : `${endpoint}/self`
}

async function fetchLogs<T>(
  endpoint: string,
  params: T,
  isAdmin: boolean,
  signal?: AbortSignal
): Promise<GetLogsResponse> {
  const paramRecord = params as unknown as Record<string, unknown>
  const queryParams = buildQueryParams({
    p: paramRecord.p || 1,
    page_size: paramRecord.page_size || 20,
    ...params,
  })
  const path = buildApiPath(endpoint, isAdmin)
  const res = await api.get(
    `${path}?${queryParams}`,
    signal ? { signal, disableDuplicate: true } : undefined
  )
  return res.data
}

async function fetchLogStats<T>(
  endpoint: string,
  params: T,
  isAdmin: boolean
): Promise<GetLogStatsResponse> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const path = buildApiPath(endpoint, isAdmin)
  const res = await api.get(`${path}/stat?${queryParams}`)
  return res.data
}

// ============================================================================
// Common Log APIs
// ============================================================================

export const getAllLogs = (params: GetLogsParams = {}, signal?: AbortSignal) =>
  fetchLogs('/api/log/', { ...params, compact: 1 }, true, signal)

export async function getLogRequestBody(
  createdAt: number,
  requestId: string,
  ref: string,
  signal?: AbortSignal
) {
  const response = await api.get<{ success: boolean; data: string }>(
    '/api/log/request_body',
    {
      params: { created_at: createdAt, request_id: requestId, ref },
      signal,
      disableDuplicate: true,
    }
  )
  if (!response.data.success || typeof response.data.data !== 'string') {
    throw createServerError(response.data)
  }
  return response.data.data
}

export async function getLogInputAnalysis(
  log: UsageLog,
  admin: NonNullable<LogOtherData['admin_info']>,
  path: string | undefined,
  signal?: AbortSignal
) {
  let ref = admin.request_body_ref
  if (!ref && admin.request_body) {
    // Older list responses can carry inline text. This also works on HTTP.
    const forge = await import('node-forge')
    ref = forge.md.sha256
      .create()
      .update(admin.request_body, 'utf8')
      .digest()
      .toHex()
  }
  const response = await api.get<{ success: boolean; data: LogInputAnalysis }>(
    '/api/log/input_analysis',
    {
      params: {
        trace_id: admin.trace_id || undefined,
        created_at: log.created_at,
        request_id: log.request_id,
        ref,
        request_path: path,
        model: log.model_name,
      },
      signal,
      disableDuplicate: true,
    }
  )
  if (!response.data.success || !response.data.data) {
    throw createServerError(response.data)
  }
  return response.data.data
}

export const getUserLogs = (
  params: Omit<GetLogsParams, 'username' | 'channel'> = {},
  signal?: AbortSignal
) => fetchLogs('/api/log', params, false, signal)

export async function getLogRetryAttempts(
  log: UsageLog,
  isAdmin: boolean,
  signal?: AbortSignal
): Promise<UsageLog[]> {
  const response = await api.get<{ success: boolean; data: UsageLog[] }>(
    isAdmin ? '/api/log/retries' : '/api/log/self/retries',
    {
      params: {
        request_id: log.request_id,
        start_timestamp: log.retry_started_at,
        end_timestamp: log.created_at,
      },
      signal,
      disableDuplicate: true,
    }
  )
  if (!response.data.success || !Array.isArray(response.data.data)) {
    throw createServerError(response.data)
  }
  return response.data.data
}

/** Read a resumable stream using the same authenticated client as the initial list. */
export async function streamUsageLogs(
  params: GetLogsParams,
  isAdmin: boolean,
  cursor: string,
  signal: AbortSignal,
  onEvent: (event: EventSourceMessage) => void
) {
  const idle = new AbortController()
  const connectionSignal = AbortSignal.any([signal, idle.signal])
  let timer: ReturnType<typeof setTimeout> | undefined
  const markActivity = () => {
    clearTimeout(timer)
    timer = setTimeout(() => idle.abort(), 75_000)
  }
  markActivity()
  try {
    const response = await api.get<ReadableStream<Uint8Array>>(
      `${buildApiPath('/api/log', isAdmin)}/stream`,
      {
        params: {
          ...params,
          cursor,
          stats: 1,
          compact: isAdmin ? 1 : undefined,
        },
        paramsSerializer: {
          serialize: (values) => buildQueryParams(values).toString(),
        },
        headers: { Accept: 'text/event-stream' },
        // Heartbeats bound inactivity; a healthy stream has no fixed lifetime.
        timeout: 0,
        adapter: 'fetch',
        responseType: 'stream',
        signal: connectionSignal,
        disableDuplicate: true,
        skipErrorHandler: true,
      }
    )
    const reader = response.data.getReader()
    const cancelRead = () => {
      void reader.cancel().catch(() => {})
    }
    connectionSignal.addEventListener('abort', cancelRead, { once: true })
    const decoder = new TextDecoder()
    const parser = createParser({ onEvent })
    try {
      while (!connectionSignal.aborted) {
        const { done, value } = await reader.read()
        if (done || connectionSignal.aborted) break
        markActivity()
        parser.feed(decoder.decode(value, { stream: true }))
      }
    } finally {
      connectionSignal.removeEventListener('abort', cancelRead)
      await reader.cancel().catch(() => {})
      reader.releaseLock()
    }
  } finally {
    clearTimeout(timer)
  }
}

export const getLogStats = (params: GetLogStatsParams = {}) =>
  fetchLogStats('/api/log', params, true)

export const getUserLogStats = (
  params: Omit<GetLogStatsParams, 'username' | 'channel'> = {}
) => fetchLogStats('/api/log', params, false)

/**
 * Stream the logs matching params, newest first. The server sends one JSON
 * log per line and ends with an API response object; a stream that ends
 * without a successful one is a failed export. Resolves with the log count.
 */
export async function exportLogs(
  params: GetLogsParams,
  isAdmin: boolean,
  options: { signal: AbortSignal; onLog: (log: UsageLog) => void }
): Promise<number> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const response = await fetch(
    withBasePath(`${buildApiPath('/api/log', isAdmin)}/export?${queryParams}`),
    {
      credentials: 'include',
      headers: await getFreshAuthHeaders(),
      signal: options.signal,
    }
  )
  if (!response.ok || !response.body) {
    const body: unknown = await response.json().catch(() => null)
    throw createServerError(body ?? { status: response.status })
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let result: { success?: unknown; data?: { count?: number } } | null = null
  for (;;) {
    const { done, value } = await reader.read()
    buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
    const lines = buffer.split('\n')
    buffer = done ? '' : (lines.pop() ?? '')
    for (const line of lines) {
      if (!line.trim()) continue
      let parsed
      try {
        parsed = JSON.parse(line)
      } catch {
        throw createServerError(null)
      }
      if (typeof parsed.success === 'boolean') result = parsed
      else options.onLog(parsed as UsageLog)
    }
    if (done) break
  }
  if (result?.success !== true) {
    throw createServerError(result)
  }
  return result.data?.count ?? 0
}

export async function getUserInfo(
  userId: number
): Promise<{ success: boolean; message?: string; data?: UserInfo }> {
  const res = await api.get(`/api/user/${userId}`)
  return res.data
}

// ============================================================================
// MjProxy (Drawing) Logs API
// ============================================================================

export const getAllMidjourneyLogs = (params: GetMidjourneyLogsParams) =>
  fetchLogs('/api/mj', params, true)

export const getUserMidjourneyLogs = (params: GetMidjourneyLogsParams) =>
  fetchLogs('/api/mj', params, false)

// ============================================================================
// Task Logs API
// ============================================================================

export const getAllTaskLogs = (params: GetTaskLogsParams) =>
  fetchLogs('/api/task', params, true)

export const getUserTaskLogs = (params: GetTaskLogsParams) =>
  fetchLogs('/api/task', params, false)

const taskArtifactRequestConfig = {
  skipBusinessError: true,
  skipErrorHandler: true,
} satisfies ApiRequestConfig

export async function getTaskArtifacts(taskId: string) {
  const response = await api.get<TaskArtifactsResponse>(
    `/api/task/${encodeURIComponent(taskId)}/artifacts`,
    taskArtifactRequestConfig
  )
  return parseTaskArtifactsResponse(response.data)
}

export async function getRequestTrace(traceId: string, signal?: AbortSignal) {
  const response = await api.get<RequestTraceResponse>('/api/log/trace', {
    params: { trace_id: traceId, metadata_only: true },
    signal,
    disableDuplicate: true,
  })
  const legs = response.data.data?.legs
  if (response.data.success !== true || !Array.isArray(legs)) {
    throw new Error('Failed to load the request trace')
  }
  return legs
}

/**
 * Fetches a binary trace payload as a blob rather than pointing an <audio> or
 * <img> at the endpoint directly, so the request carries the same credentials
 * as every other call instead of relying on the browser's cookie behaviour.
 */
export async function getRequestTraceObject(
  traceId: string,
  seq: number,
  signal?: AbortSignal
) {
  const response = await api.get<Blob>('/api/log/trace/object', {
    params: { trace_id: traceId, seq },
    responseType: 'blob',
    signal,
    disableDuplicate: true,
  })
  return response.data
}

/** Shared fetch adapter keeps console authentication and cancellation intact. */
export async function getRequestTraceBodyStream(
  traceId: string,
  seq: number,
  view: 'body' | 'rendered',
  signal: AbortSignal
) {
  const response = await api.get<ReadableStream<Uint8Array>>(
    '/api/log/trace/body',
    {
      params: {
        trace_id: traceId,
        seq,
        ...(view === 'rendered' ? { view } : {}),
      },
      adapter: 'fetch',
      responseType: 'stream',
      signal,
      disableDuplicate: true,
    }
  )
  return response.data
}
