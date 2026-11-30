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
import { CreditCard, Receipt, Wallet } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { QuotaDetailsPopover } from '@/components/quota-details-popover'
import { Button } from '@/components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { formatQuotaWithCurrency, getCurrencyDisplay } from '@/lib/currency'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'
import { useSystemConfigStore } from '@/stores/system-config-store'

import type { UserSubscriptionSummary } from '../types'

type UserQuotaCellProps = {
  remaining: number
  subscriptions?: UserSubscriptionSummary[]
  onManageSubscriptions?: () => void
  used: number
}

export function UserQuotaCell(props: UserQuotaCellProps) {
  const { t } = useTranslation()
  useSystemConfigStore((state) => state.config.currency)

  const { meta: currency } = getCurrencyDisplay()
  const quotaUnit = currency.kind === 'tokens' ? t('Tokens') : currency.symbol
  const formattedRemaining = formatQuotaWithCurrency(props.remaining, {
    showSymbol: false,
  })
  const formattedUsed = formatQuotaWithCurrency(props.used, {
    showSymbol: false,
  })
  const subscriptionCount = props.subscriptions?.length
  let subscriptionLabel = t('Subscription usage unavailable')
  if (subscriptionCount === 0) {
    subscriptionLabel = t('No active subscriptions')
  } else if (subscriptionCount !== undefined) {
    subscriptionLabel = t('Active subscriptions: {{count}}', {
      count: subscriptionCount,
    })
  }
  const subscriptionClassName = cn(
    'inline-flex h-7 shrink-0 items-center gap-1 px-1.5 text-xs tabular-nums',
    subscriptionCount ? 'text-primary' : 'text-muted-foreground'
  )

  return (
    <div className='flex w-full min-w-0 items-center gap-2'>
      <QuotaDetailsPopover
        className='flex-1'
        title={`${t('Quota')} (${quotaUnit})`}
        triggerLabel={`${t('Available Balance')} ${formattedRemaining}; ${t('Used amount')} ${formattedUsed}`}
        details={[
          { label: t('Available Balance'), value: formattedRemaining },
          { label: t('Total Used'), value: formattedUsed },
        ]}
      >
        <span className='grid min-w-0 gap-y-1 text-sm tabular-nums'>
          <span className='flex min-w-0 items-center gap-2'>
            <Tooltip>
              <TooltipTrigger
                render={
                  <span
                    role='img'
                    aria-label={t('Available Balance')}
                    className='text-muted-foreground shrink-0'
                  />
                }
              >
                <Wallet className='size-3.5' aria-hidden='true' />
              </TooltipTrigger>
              <TooltipContent>{t('Available Balance')}</TooltipContent>
            </Tooltip>
            <span
              className={cn(
                props.remaining < 0 && 'text-destructive',
                props.remaining === 0 && 'text-muted-foreground'
              )}
            >
              {formattedRemaining}
            </span>
          </span>
          <span
            data-table-text='secondary'
            className='text-muted-foreground flex min-w-0 items-center gap-2 text-xs font-normal'
          >
            <Tooltip>
              <TooltipTrigger
                render={
                  <span
                    role='img'
                    aria-label={t('Used amount')}
                    className='shrink-0'
                  />
                }
              >
                <Receipt className='size-3.5' aria-hidden='true' />
              </TooltipTrigger>
              <TooltipContent>{t('Used amount')}</TooltipContent>
            </Tooltip>
            <span>{formattedUsed}</span>
          </span>
        </span>
      </QuotaDetailsPopover>
      <Tooltip>
        <TooltipTrigger
          render={
            props.onManageSubscriptions ? (
              <Button
                variant='ghost'
                size='xs'
                className={subscriptionClassName}
                aria-label={`${t('Manage Subscriptions')}: ${subscriptionLabel}`}
                onClick={props.onManageSubscriptions}
              />
            ) : (
              <span
                role='img'
                aria-label={subscriptionLabel}
                tabIndex={0}
                className={subscriptionClassName}
              />
            )
          }
        >
          <CreditCard className='size-3.5' aria-hidden='true' />
          <span>
            {subscriptionCount === undefined
              ? '—'
              : formatNumber(subscriptionCount)}
          </span>
        </TooltipTrigger>
        <TooltipContent>{subscriptionLabel}</TooltipContent>
      </Tooltip>
    </div>
  )
}
