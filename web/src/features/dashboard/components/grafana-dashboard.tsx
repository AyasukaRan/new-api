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
import { ExternalLink } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { useTheme } from '@/context/theme-provider'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import {
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

const GRAFANA_PATH = '/grafana/d/new-api-gateway/gateway'

export function GrafanaDashboard() {
  const { t } = useTranslation()
  const { resolvedTheme } = useTheme()
  const frameUrl = `${GRAFANA_PATH}?theme=${resolvedTheme}`
  const userId = useAuthStore((state) => state.auth.user?.id)
  const role = useAuthStore((state) => state.auth.user?.role ?? ROLE.GUEST)
  const isAdmin = role >= ROLE.ADMIN
  const session = useQuery({
    queryKey: ['dashboard', 'grafana-session', userId, role],
    enabled: isAdmin && userId != null,
    queryFn: async ({ signal }) => {
      const response = await api.post<{
        success: boolean
        data?: { url: string; expires_at: number }
      }>('/api/dashboard/grafana/session', {}, { signal })
      const data = requireServerSuccess(response.data).data
      if (
        data?.url !== GRAFANA_PATH ||
        !Number.isFinite(data.expires_at) ||
        data.expires_at <= Date.now() / 1000
      ) {
        throw new Error('Invalid response')
      }
      return data
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchInterval: 5 * 60 * 1000,
    refetchOnWindowFocus: true,
    meta: { errorToast: false },
  })

  if (!isAdmin || userId == null) return null
  if (session.isError) {
    return (
      <ErrorState
        title={t('Failed to load dashboard')}
        description={getServerErrorMessage(session.error)}
        onRetry={() => void session.refetch()}
      />
    )
  }
  if (!session.isSuccess) return <LoadingState />

  return (
    <div className='space-y-2'>
      <div className='flex justify-end'>
        <Button
          variant='ghost'
          size='sm'
          role='link'
          render={
            <a href={frameUrl} target='_blank' rel='noopener noreferrer' />
          }
        >
          <ExternalLink className='size-4' aria-hidden='true' />
          {t('Open in new tab')}
        </Button>
      </div>
      {/* Grafana is a trusted same-origin app. Server session, role and Origin checks enforce access; this sandbox limits navigation and popups, not origin access. */}
      {/* eslint-disable react/iframe-missing-sandbox */}
      <iframe
        title='Grafana'
        src={frameUrl}
        className='bg-background min-h-[75dvh] w-full flex-1 rounded-xl border'
        referrerPolicy='same-origin'
        sandbox='allow-scripts allow-same-origin allow-forms allow-downloads'
      />
      {/* eslint-enable react/iframe-missing-sandbox */}
    </div>
  )
}
