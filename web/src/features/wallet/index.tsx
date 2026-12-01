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
import { History } from 'lucide-react'
import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { getSelf } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { requireServerSuccess } from '@/lib/server-error-message'

import { BillingHistoryDialog } from './components/dialogs/billing-history-dialog'
import { SubscriptionPlansCard } from './components/subscription-plans-card'
import { WalletStatsCard } from './components/wallet-stats-card'
import type { UserWalletData } from './types'

interface WalletProps {
  initialShowHistory?: boolean
}

export function Wallet({ initialShowHistory = false }: WalletProps) {
  const { t } = useTranslation()
  const [user, setUser] = useState<UserWalletData | null>(null)
  const [userLoading, setUserLoading] = useState(true)
  const [billingDialogOpen, setBillingDialogOpen] = useState(initialShowHistory)

  useEffect(() => {
    let active = true
    getSelf()
      .then(requireServerSuccess)
      .then((response) => {
        if (active) setUser(response.data ?? null)
      })
      .finally(() => {
        if (active) setUserLoading(false)
      })
      .catch((error: unknown) => {
        if (active) handleServerError(error)
      })
    return () => {
      active = false
    }
  }, [])

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>{t('Wallet')}</SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='mx-auto flex w-full max-w-7xl flex-col gap-4 sm:gap-5'>
          <WalletStatsCard user={user} loading={userLoading} />
          <div className='flex flex-wrap items-center justify-between gap-3'>
            <p className='text-muted-foreground text-sm'>
              {t('Balance and subscriptions are managed by an administrator.')}
            </p>
            <Button
              variant='outline'
              size='sm'
              onClick={() => setBillingDialogOpen(true)}
            >
              <History className='size-4' />
              {t('Billing History')}
            </Button>
          </div>
          <SubscriptionPlansCard />
        </div>
        {billingDialogOpen && (
          <BillingHistoryDialog open onOpenChange={setBillingDialogOpen} />
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
