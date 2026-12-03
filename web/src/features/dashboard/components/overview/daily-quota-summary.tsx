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
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Progress, ProgressValue } from '@/components/ui/progress'
import { getSelf } from '@/lib/api'
import { formatQuota } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore, type AuthUser } from '@/stores/auth-store'

export function DailyQuotaSummary() {
  const { t } = useTranslation()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const dailyQuery = useQuery({
    queryKey: ['dashboard', 'self', userId],
    queryFn: async () => {
      const response = requireServerSuccess(await getSelf())
      const user: AuthUser | undefined = response.data
      return user?.daily_quota ?? null
    },
    enabled: userId != null,
    staleTime: 30 * 1000,
    refetchInterval: 60 * 1000,
    refetchIntervalInBackground: false,
    gcTime: 0,
    placeholderData: undefined,
  })
  const daily = dailyQuery.data
  const limited = daily != null && daily.limit > 0
  const progress = limited
    ? Math.min(100, Math.max(0, (daily.used / daily.limit) * 100))
    : 0
  let remainingDisplay = t('Unlimited')
  if (limited) {
    remainingDisplay =
      daily.remaining == null ? t('Unavailable') : formatQuota(daily.remaining)
  }

  return (
    <div
      role='group'
      aria-label={t('Daily billing usage')}
      aria-busy={dailyQuery.isLoading}
      className='bg-card mt-3 rounded-xl border p-3 sm:px-4'
    >
      <div className='flex flex-wrap items-baseline justify-between gap-2'>
        <h4 className='text-sm font-semibold'>{t('Daily billing usage')}</h4>
        <span className='text-muted-foreground text-xs'>
          {t('Resets daily at 00:00 (UTC+8)')}
        </span>
      </div>
      {dailyQuery.isLoading && <LoadingState size='sm' className='min-h-20' />}
      {!dailyQuery.isLoading && (dailyQuery.isError || !daily?.ready) && (
        <ErrorState
          title={t('Daily billing limit is unavailable')}
          className='min-h-20'
          onRetry={() => void dailyQuery.refetch()}
        />
      )}
      {!dailyQuery.isLoading && !dailyQuery.isError && daily?.ready && (
        <>
          <dl className='mt-3 grid grid-cols-3 gap-3'>
            <div className='min-w-0'>
              <dt className='text-muted-foreground text-xs'>
                {t('Used today')}
              </dt>
              <dd className='mt-1 text-sm font-semibold break-all tabular-nums sm:text-lg'>
                {formatQuota(daily.used)}
              </dd>
            </div>
            <div className='min-w-0'>
              <dt className='text-muted-foreground text-xs'>
                {t('Daily limit')}
              </dt>
              <dd className='mt-1 text-sm font-semibold break-all tabular-nums sm:text-lg'>
                {limited ? formatQuota(daily.limit) : t('Unlimited')}
              </dd>
            </div>
            <div className='min-w-0'>
              <dt className='text-muted-foreground text-xs'>
                {t('Remaining')}
              </dt>
              <dd className='mt-1 text-sm font-semibold break-all tabular-nums sm:text-lg'>
                {remainingDisplay}
              </dd>
            </div>
          </dl>
          {limited && (
            <Progress
              value={progress}
              aria-label={t('Daily limit usage')}
              className='mt-3 gap-1'
            >
              <ProgressValue />
            </Progress>
          )}
          {daily.reserved > 0 && (
            <p className='text-muted-foreground mt-2 text-xs'>
              {t('Reserved for in-flight requests: {{amount}}', {
                amount: formatQuota(daily.reserved),
              })}
            </p>
          )}
        </>
      )}
    </div>
  )
}
