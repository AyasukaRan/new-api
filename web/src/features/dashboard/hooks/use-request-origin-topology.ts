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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  EMPTY_REQUEST_ORIGIN_TOPOLOGY,
  requestOriginTopologySchema,
  type RequestOriginTopology,
} from '../lib/request-origin-topology'

const topologyResponseSchema = z.object({
  topology: requestOriginTopologySchema,
  writable: z.boolean(),
})

export function useRequestOriginTopology() {
  const user = useAuthStore((state) => state.auth.user)
  const isAdmin = Boolean(user && user.role >= ROLE.ADMIN)
  const queryClient = useQueryClient()
  const queryKey = ['request-origin-topology', user?.id, user?.role]
  const query = useQuery({
    queryKey,
    queryFn: async ({ signal }) => {
      const response = await api.get('/api/data/origins/topology', {
        signal,
        disableDuplicate: true,
      })
      return topologyResponseSchema.parse(
        requireServerSuccess(response.data).data
      )
    },
    enabled: isAdmin,
    staleTime: 30_000,
  })
  const writable = Boolean(
    user &&
    user.role >= ROLE.SUPER_ADMIN &&
    query.isSuccess &&
    query.data.writable
  )
  const mutation = useMutation({
    mutationFn: async (topology: RequestOriginTopology) => {
      if (!writable) throw new Error('Request topology is read-only.')
      const response = await api.put('/api/option/', {
        key: 'RequestOriginTopology',
        value: JSON.stringify(requestOriginTopologySchema.parse(topology)),
      })
      return topologyResponseSchema.parse(
        requireServerSuccess(response.data).data
      )
    },
    onSuccess: (data) => {
      queryClient.setQueryData(queryKey, data)
      void queryClient.invalidateQueries({
        queryKey: ['request-origin-topology'],
      })
    },
    // The editor retains the draft and displays the failed save inline.
    meta: { errorToast: false },
  })
  return {
    query,
    topology: isAdmin
      ? (query.data?.topology ?? EMPTY_REQUEST_ORIGIN_TOPOLOGY)
      : EMPTY_REQUEST_ORIGIN_TOPOLOGY,
    writable,
    setTopology: async (topology: RequestOriginTopology) => {
      await mutation.mutateAsync(topology)
    },
  }
}
