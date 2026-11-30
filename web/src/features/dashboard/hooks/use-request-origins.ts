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
import { useQuery } from '@tanstack/react-query'
import { isAxiosError } from 'axios'
import { useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'

import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { isDomesticRequestOrigin } from '../lib/request-origin-layout'
import {
  getRequestOrigins,
  isRequestOriginPoint,
  isRequestOriginDestination,
  isRequestOriginRoute,
  streamRequestOrigins,
  type RequestOriginPoint,
  type RequestOriginDestination,
  type RequestOriginsSnapshot,
  type RequestOriginsParams,
} from '../lib/request-origins-api'

export interface RequestOriginPulse extends RequestOriginPoint {
  pulse_id: string
  destination?: RequestOriginDestination
}

type ActivityLocation = Pick<
  RequestOriginPoint,
  'location_id' | 'country_code' | 'last_seen'
>

function requestActivityLocations(
  snapshot?: Pick<RequestOriginsSnapshot, 'points' | 'destinations'>
): ActivityLocation[] {
  return [
    ...(snapshot?.points ?? []).map((point) => ({
      ...point,
      location_id: `source:${point.location_id}`,
    })),
    ...(snapshot?.destinations ?? []).flatMap((destination) =>
      destination.location
        ? [
            {
              location_id: `destination:${destination.destination_id}`,
              country_code: destination.location.country_code,
              last_seen: destination.last_seen,
            },
          ]
        : []
    ),
  ]
}

type StreamStatus =
  | 'connecting'
  | 'live'
  | 'reconnecting'
  | 'paused'
  | 'history'

export function useRequestOrigins(options: {
  params?: RequestOriginsParams
  hours: number
  paused: boolean
}) {
  const userId = useAuthStore((state) => state.auth.user?.id)
  const role = useAuthStore((state) => state.auth.user?.role)
  const isAdmin = Boolean(role && role >= ROLE.ADMIN)
  const [periodEnd] = useState(() => Math.floor(Date.now() / 1000))
  const [activity, setActivity] = useState<{
    scope: string
    pulses: RequestOriginPulse[]
    destinations: RequestOriginDestination[]
    pendingInternational: ActivityLocation[]
    status: StreamStatus
  }>()
  const checkpoint = useRef<{
    scope: string
    cursor: string
    seen: Set<string>
    destinations: RequestOriginDestination[]
    pendingInternational: ActivityLocation[]
    refreshingInternational: boolean
  }>(undefined)
  const requestedStart = options.params?.start_timestamp
  const requestedEnd = options.params?.end_timestamp
  const requestedUsername = isAdmin ? options.params?.username : undefined
  const params = useMemo(
    () => ({
      start_timestamp: requestedStart ?? periodEnd - options.hours * 3600,
      end_timestamp: requestedEnd ?? periodEnd,
      ...(requestedUsername ? { username: requestedUsername } : {}),
    }),
    [requestedStart, requestedEnd, requestedUsername, options.hours, periodEnd]
  )
  const scope = JSON.stringify([userId, role, params, options.hours])
  const live = useMemo(
    () =>
      requestedEnd === undefined ||
      requestedEnd >= Math.floor(Date.now() / 1000) - 90,
    [requestedEnd]
  )
  const query = useQuery({
    queryKey: ['dashboard', 'request-origins', userId, role, params],
    queryFn: ({ signal }) => {
      if (!live) return getRequestOrigins(params, isAdmin, signal)
      const now = Math.floor(Date.now() / 1000)
      return getRequestOrigins(
        {
          ...params,
          start_timestamp: options.params
            ? params.start_timestamp
            : now - options.hours * 3600,
          end_timestamp: now,
        },
        isAdmin,
        signal
      )
    },
    enabled: userId != null,
    staleTime: 30_000,
    refetchInterval: live && !options.paused ? 30_000 : false,
    meta: { errorToast: false },
  })
  const latestSnapshot = useEffectEvent(() => query.data)
  const reload = useEffectEvent(() => query.refetch())
  const reloadInternational = useEffectEvent(() => {
    if (!query.isFetching) return query.refetch()
  })
  const ready = query.data?.geoip_available === true
  const destinations = useMemo(() => {
    const byId = new Map(
      (query.data?.destinations ?? []).map((destination) => [
        destination.destination_id,
        destination,
      ])
    )
    if (activity?.scope === scope) {
      for (const destination of activity.destinations) {
        if (
          destination.last_seen >= (query.data?.sample_start ?? 0) &&
          destination.last_seen >
            (byId.get(destination.destination_id)?.last_seen ?? 0)
        ) {
          const confirmed = byId.get(destination.destination_id)
          byId.set(destination.destination_id, {
            ...destination,
            count: confirmed?.count ?? destination.count,
          })
        }
      }
    }
    return [...byId.values()]
  }, [query.data, activity, scope])
  const hasInternationalActivity = useMemo(() => {
    if (activity?.scope !== scope) return false
    const confirmed = new Map(
      requestActivityLocations(query.data).map((point) => [
        point.location_id,
        point.last_seen,
      ])
    )
    return activity.pendingInternational.some(
      (point) =>
        point.last_seen >= (query.data?.sample_start ?? 0) &&
        point.last_seen > (confirmed.get(point.location_id) ?? 0)
    )
  }, [activity, scope, query.data])

  useEffect(() => {
    if (options.paused || !live) {
      setActivity((previous) => ({
        scope,
        status: options.paused ? 'paused' : 'history',
        pulses: [],
        destinations: previous?.scope === scope ? previous.destinations : [],
        pendingInternational:
          previous?.scope === scope ? previous.pendingInternational : [],
      }))
      return
    }
    if (!ready) return
    let stopped = false
    let active: AbortController | undefined
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    let pulseTimer: ReturnType<typeof setTimeout> | undefined
    let retryDelay = 1000
    if (checkpoint.current?.scope !== scope) {
      checkpoint.current = {
        scope,
        cursor: latestSnapshot()?.cursor ?? '',
        seen: new Set([
          ...(latestSnapshot()?.points ?? []).map(
            (point) => `${point.location_id}:${point.last_seen}`
          ),
          ...(latestSnapshot()?.routes ?? []).map(
            (route) =>
              `${route.source_location_id}:${route.destination_id}:${route.last_seen}`
          ),
        ]),
        pendingInternational: [],
        destinations: [],
        refreshingInternational: false,
      }
    }
    const current = checkpoint.current
    let cursor = current.cursor
    const seen = current.seen
    const publishStatus = (status: StreamStatus) =>
      setActivity((previous) => ({
        scope,
        status,
        pulses:
          status !== 'connecting' &&
          status !== 'paused' &&
          previous?.scope === scope
            ? previous.pulses
            : [],
        pendingInternational: current.pendingInternational,
        destinations: current.destinations,
      }))
    const connect = async () => {
      if (stopped || active || document.hidden) return
      const connection = new AbortController()
      active = connection
      let reset = false
      publishStatus('connecting')
      try {
        // Omit the end so this connection follows newly arriving requests.
        await streamRequestOrigins(
          {
            start_timestamp: params.start_timestamp,
            username: params.username,
          },
          isAdmin,
          cursor,
          connection.signal,
          (event) => {
            if (stopped || connection.signal.aborted) return
            if (event.event === 'reset') {
              reset = true
              connection.abort()
              return
            }
            if (event.event === 'ready') {
              retryDelay = 1000
              publishStatus('live')
              return
            }
            if (event.event !== 'origins') return
            const batch = JSON.parse(event.data) as {
              cursor?: string
              points?: unknown[]
              destinations?: unknown[]
              routes?: unknown[]
            }
            if (
              !batch.cursor ||
              !Array.isArray(batch.points) ||
              !batch.points.every(isRequestOriginPoint) ||
              (batch.destinations !== undefined &&
                (!Array.isArray(batch.destinations) ||
                  !batch.destinations.every(isRequestOriginDestination))) ||
              (batch.routes !== undefined &&
                (!Array.isArray(batch.routes) ||
                  !batch.routes.every(isRequestOriginRoute)))
            ) {
              reset = true
              connection.abort()
              return
            }
            cursor = batch.cursor
            current.cursor = cursor
            const pulses: RequestOriginPulse[] = []
            const snapshot = latestSnapshot()
            const confirmedDestinations = new Map(
              (snapshot?.destinations ?? []).map((destination) => [
                destination.destination_id,
                destination.last_seen,
              ])
            )
            current.destinations = [
              ...new Map(
                [
                  ...current.destinations.filter(
                    (destination) =>
                      destination.last_seen >= (snapshot?.sample_start ?? 0) &&
                      destination.last_seen >
                        (confirmedDestinations.get(
                          destination.destination_id
                        ) ?? 0)
                  ),
                  ...(batch.destinations ?? []),
                ].map((destination) => [
                  destination.destination_id,
                  destination,
                ])
              ).values(),
            ].slice(-500)
            const destinations = new Map(
              [
                ...(snapshot?.destinations ?? []),
                ...(batch.destinations ?? []),
              ].map((destination) => [destination.destination_id, destination])
            )
            const sourcePoints = new Map(
              [...(snapshot?.points ?? []), ...batch.points].map((point) => [
                point.location_id,
                point,
              ])
            )
            const routedSources = new Set<string>()
            for (const route of batch.routes ?? []) {
              const source = sourcePoints.get(route.source_location_id)
              const destination = destinations.get(route.destination_id)
              if (
                !source ||
                !destination?.location ||
                destination.status !== 'located'
              ) {
                continue
              }
              routedSources.add(source.location_id)
              const key = `${route.source_location_id}:${route.destination_id}:${route.last_seen}`
              if (seen.has(key)) continue
              seen.add(key)
              pulses.push({
                ...source,
                count: route.count,
                last_seen: route.last_seen,
                pulse_id: key,
                destination,
              })
            }
            for (const point of batch.points) {
              const key = `${point.location_id}:${point.last_seen}`
              if (seen.has(key)) continue
              seen.add(key)
              if (!routedSources.has(point.location_id)) {
                pulses.push({ ...point, pulse_id: key })
              }
            }
            while (seen.size > 1000) {
              const oldest = seen.values().next()
              if (oldest.done) break
              seen.delete(oldest.value)
            }
            if (!pulses.length) return
            const confirmed = new Map(
              requestActivityLocations(snapshot).map((point) => [
                point.location_id,
                point.last_seen,
              ])
            )
            const pending = new Map(
              current.pendingInternational
                .filter(
                  (point) =>
                    point.last_seen >= (snapshot?.sample_start ?? 0) &&
                    point.last_seen > (confirmed.get(point.location_id) ?? 0)
                )
                .map((point) => [point.location_id, point])
            )
            const hadPending = pending.size > 0
            for (const point of requestActivityLocations({
              points: batch.points,
              destinations: batch.destinations,
            })) {
              if (
                !isDomesticRequestOrigin(point) &&
                point.last_seen >= (snapshot?.sample_start ?? 0) &&
                point.last_seen > (confirmed.get(point.location_id) ?? 0)
              ) {
                pending.set(point.location_id, point)
              }
            }
            current.pendingInternational = [...pending.values()].slice(-100)
            setActivity((previous) => ({
              scope,
              status: 'live',
              pendingInternational: current.pendingInternational,
              destinations: current.destinations,
              pulses: [
                ...(previous?.scope === scope ? previous.pulses : []),
                ...pulses,
              ].slice(-60),
            }))
            if (
              !hadPending &&
              pending.size > 0 &&
              requestActivityLocations(snapshot).every(
                isDomesticRequestOrigin
              ) &&
              !current.refreshingInternational
            ) {
              const refresh = reloadInternational()
              if (refresh) {
                current.refreshingInternational = true
                void refresh.finally(() => {
                  current.refreshingInternational = false
                })
              }
            }
            clearTimeout(pulseTimer)
            pulseTimer = setTimeout(() => {
              if (!stopped) {
                setActivity((previous) =>
                  previous?.scope === scope
                    ? { ...previous, pulses: [] }
                    : previous
                )
              }
            }, 3000)
          }
        )
      } catch (error) {
        if (
          isAxiosError(error) &&
          [401, 403].includes(error.response?.status ?? 0)
        ) {
          stopped = true
          publishStatus('paused')
          return
        }
        if (!connection.signal.aborted) publishStatus('reconnecting')
      } finally {
        active = undefined
      }
      if (stopped || document.hidden) return
      if (reset) {
        const result = await reload()
        if (stopped) return
        cursor = result.data?.cursor ?? cursor
        current.cursor = cursor
      }
      retryTimer = setTimeout(() => void connect(), retryDelay)
      retryDelay = Math.min(retryDelay * 2, 10_000)
    }
    const onVisibility = () => {
      clearTimeout(retryTimer)
      if (document.hidden) {
        active?.abort()
        setActivity({
          scope,
          status: 'paused',
          pulses: [],
          pendingInternational: current.pendingInternational,
          destinations: current.destinations,
        })
      } else {
        void reload()
        void connect()
      }
    }
    document.addEventListener('visibilitychange', onVisibility)
    void connect()
    return () => {
      stopped = true
      active?.abort()
      clearTimeout(retryTimer)
      clearTimeout(pulseTimer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [scope, ready, options.paused, live, isAdmin, params])

  let status: StreamStatus =
    activity?.scope === scope ? activity.status : 'connecting'
  if (!live) status = 'history'
  if (options.paused) status = 'paused'
  return {
    query,
    status,
    pulses: !options.paused && activity?.scope === scope ? activity.pulses : [],
    params,
    isAdmin,
    live,
    hasInternationalActivity,
    destinations,
  }
}
