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
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'
import { useRequestOriginTopologyStore } from '@/stores/request-origin-topology-store'

import {
  EMPTY_REQUEST_ORIGIN_TOPOLOGY,
  type RequestOriginTopology,
} from '../lib/request-origin-topology'

export function useRequestOriginTopology() {
  const user = useAuthStore((state) => state.auth.user)
  const topology = useRequestOriginTopologyStore((state) =>
    user && user.role >= ROLE.ADMIN
      ? (state.byUser[user.id] ?? EMPTY_REQUEST_ORIGIN_TOPOLOGY)
      : EMPTY_REQUEST_ORIGIN_TOPOLOGY
  )
  const update = useRequestOriginTopologyStore((state) => state.setTopology)
  return {
    topology,
    setTopology: (value: RequestOriginTopology) => {
      if (user && user.role >= ROLE.ADMIN) update(user.id, value)
    },
  }
}
