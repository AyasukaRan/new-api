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
import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'

import {
  requestOriginTopologySchema,
  type RequestOriginTopology,
} from '@/features/dashboard/lib/request-origin-topology'

interface RequestOriginTopologyState {
  byUser: Record<string, RequestOriginTopology>
  setTopology: (userId: number, topology: RequestOriginTopology) => void
}

// Preview preferences only; no server routing or synchronization settings change.
export const useRequestOriginTopologyStore =
  create<RequestOriginTopologyState>()(
    persist(
      (set) => ({
        byUser: {},
        setTopology: (userId, topology) => {
          const result = requestOriginTopologySchema.safeParse(topology)
          if (!result.success) return
          set((state) => ({
            byUser: { ...state.byUser, [userId]: result.data },
          }))
        },
      }),
      {
        name: 'request-origin-topology-preview-v1',
        version: 1,
        storage: createJSONStorage(() => ({
          getItem: (name) => {
            try {
              return localStorage.getItem(name)
            } catch {
              return null
            }
          },
          setItem: (name, value) => {
            try {
              localStorage.setItem(name, value)
            } catch {
              /* Keep the in-memory preview available. */
            }
          },
          removeItem: (name) => {
            try {
              localStorage.removeItem(name)
            } catch {
              /* Storage may be disabled by the browser. */
            }
          },
        })),
        partialize: (state) => ({ byUser: state.byUser }),
        merge: (saved, current) => {
          if (
            !saved ||
            typeof saved !== 'object' ||
            !('byUser' in saved) ||
            !saved.byUser ||
            typeof saved.byUser !== 'object'
          ) {
            return current
          }
          const byUser: Record<string, RequestOriginTopology> = {}
          for (const [user, value] of Object.entries(saved.byUser)) {
            const result = requestOriginTopologySchema.safeParse(value)
            if (result.success && /^\d+$/.test(user)) byUser[user] = result.data
          }
          return { ...current, byUser }
        },
      }
    )
  )
