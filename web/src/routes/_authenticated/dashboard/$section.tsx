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
import { createFileRoute, Navigate, redirect } from '@tanstack/react-router'

import { Dashboard } from '@/features/dashboard'
import {
  DASHBOARD_SECTION_IDS,
  DASHBOARD_DEFAULT_SECTION,
} from '@/features/dashboard/section-registry'
import { NativeDashboardPage } from '@/features/native-dashboard'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute('/_authenticated/dashboard/$section')({
  beforeLoad: ({ params }) => {
    const validSections = DASHBOARD_SECTION_IDS as unknown as string[]
    const isAdmin =
      (useAuthStore.getState().auth.user?.role ?? ROLE.GUEST) >= ROLE.ADMIN
    if (
      !validSections.includes(params.section) ||
      (!isAdmin && params.section !== DASHBOARD_DEFAULT_SECTION)
    ) {
      throw redirect({
        to: '/dashboard/$section',
        params: { section: DASHBOARD_DEFAULT_SECTION },
        replace: true,
      })
    }
    if (
      params.section === 'models' ||
      params.section === 'flow' ||
      params.section === 'users'
    ) {
      throw redirect({
        to: '/dashboard/$section',
        params: { section: 'custom' },
        hash: params.section === 'flow' ? 'flow' : 'monitoring',
        replace: true,
        search: (previous) => {
          const search: Record<string, unknown> = { ...previous }
          delete search.editPanel
          delete search.tab
          delete search.viewPanel
          return search
        },
      })
    }
  },
  component: DashboardRoute,
})

function DashboardRoute() {
  const { section } = Route.useParams()
  const role = useAuthStore((state) => state.auth.user?.role ?? ROLE.GUEST)
  if (section !== DASHBOARD_DEFAULT_SECTION && role < ROLE.ADMIN) {
    return (
      <Navigate
        to='/dashboard/$section'
        params={{ section: DASHBOARD_DEFAULT_SECTION }}
        replace
      />
    )
  }
  return section === 'custom' ? <NativeDashboardPage /> : <Dashboard />
}
