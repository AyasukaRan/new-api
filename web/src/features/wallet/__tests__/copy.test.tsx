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
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider, initReactI18next } from 'react-i18next'
import { beforeEach, expect, it, vi } from 'vitest'

import { BillingHistoryDialog } from '@/features/wallet/components/dialogs/billing-history-dialog'
import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import { Wallet } from '..'
import { RechargeFormCard } from '../components/recharge-form-card'

const i18n = createInstance()

beforeEach(async () => {
  vi.restoreAllMocks()
  await i18n.use(initReactI18next).init({
    lng: 'zh',
    fallbackLng: false,
    nsSeparator: false,
    resources: { en, zh },
    interpolation: { escapeValue: false },
  })
})

it('keeps balance, assigned subscriptions, and history without self-service credit actions', async () => {
  await i18n.changeLanguage('en')
  const subscription = {
    id: 12,
    plan_id: 4,
    status: 'active',
    start_time: 1700000000,
    end_time: 2200000000,
    amount_total: 1000000,
    amount_used: 250000,
    next_reset_time: 2100000000,
  }
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    let data: unknown
    if (url === '/api/user/self') {
      data = { quota: 5000000, used_quota: 250000, request_count: 42 }
    } else if (url === '/api/subscription/plans') {
      data = [{ plan: { id: 4, title: 'Assigned plan', price_amount: 20 } }]
    } else if (url === '/api/subscription/self') {
      data = {
        billing_preference: 'subscription_first',
        subscriptions: [{ subscription }],
        all_subscriptions: [{ subscription }],
      }
    } else if (url.startsWith('/api/user/topup/self?')) {
      data = {
        total: 1,
        items: [
          {
            id: 1,
            trade_no: 'old-order',
            status: 'pending',
            amount: 10,
            money: 10,
            payment_method: 'stripe',
            create_time: 1,
          },
        ],
      }
    } else {
      throw new Error(`Unexpected wallet request: ${url}`)
    }
    return { data: { success: true, data } }
  })
  render(
    <I18nextProvider i18n={i18n}>
      <Wallet />
    </I18nextProvider>
  )
  expect(
    await screen.findByText('Assigned plan · Subscription #12')
  ).toBeVisible()
  expect(screen.getByText('Current Balance')).toBeVisible()
  expect(screen.getByText('42')).toBeVisible()
  expect(screen.getByText(/Next reset/)).toBeVisible()
  expect(
    screen.getByText(
      'Balance and subscriptions are managed by an administrator.'
    )
  ).toBeVisible()
  expect(
    screen.queryByRole('button', {
      name: /Subscribe Now|Redeem|Recharge|Check.?in/i,
    })
  ).not.toBeInTheDocument()
  expect(get).not.toHaveBeenCalledWith('/api/user/topup/info')

  await userEvent.click(screen.getByRole('button', { name: 'Billing History' }))
  expect(await screen.findByText('old-order')).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Complete Order' })
  ).not.toBeInTheDocument()
})

it('translates billing history statuses and updates them when the language changes', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        total: 3,
        items: ['success', 'pending', 'expired'].map((status, id) => ({
          id,
          status,
          amount: 10,
          money: 10,
          trade_no: `order-${id}`,
          payment_method: 'stripe',
          create_time: 1,
        })),
      },
    },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <BillingHistoryDialog open onOpenChange={vi.fn()} />
    </I18nextProvider>
  )
  await screen.findByText('order-0')
  for (const label of ['成功', '待确认', '已过期']) {
    expect(screen.getByText(label)).toBeVisible()
  }
  await act(() => i18n.changeLanguage('en'))
  for (const label of ['Success', 'Pending', 'Expired']) {
    expect(screen.getByText(label)).toBeVisible()
  }
})

it.each([
  { priceRatio: 7.3, paid: '584', saved: '146', full: '146' },
  { priceRatio: 0.000123, paid: '0.0098', saved: '0.0025', full: '0.0025' },
])(
  'translates recharge presets and minimum amount without changing precision at price ratio $priceRatio',
  async ({ priceRatio, paid, saved, full }) => {
    render(
      <I18nextProvider i18n={i18n}>
        <RechargeFormCard
          topupInfo={{
            enable_online_topup: true,
            enable_stripe_topup: false,
            pay_methods: [],
            min_topup: 1,
            stripe_min_topup: 1,
            amount_options: [100, 20],
            discount: {},
          }}
          presetAmounts={[{ value: 100, discount: 0.8 }, { value: 20 }]}
          selectedPreset={null}
          topupAmount={1}
          paymentAmount={priceRatio}
          priceRatio={priceRatio}
          calculating={false}
          paymentLoading={null}
          redemptionCode=''
          redeeming={false}
          onSelectPreset={vi.fn()}
          onTopupAmountChange={vi.fn()}
          onPaymentMethodSelect={vi.fn()}
          onRedemptionCodeChange={vi.fn()}
          onRedeem={vi.fn()}
        />
      </I18nextProvider>
    )
    expect(screen.getByRole('button', { name: /^100 / })).toHaveTextContent(
      `优惠 20%支付 ${paid} • 节省 ${saved}`
    )
    expect(screen.getByRole('button', { name: /^20 / })).toHaveTextContent(
      `支付 ${full}`
    )
    expect(screen.getByPlaceholderText('最低 1')).toBeVisible()
    await act(() => i18n.changeLanguage('en'))
    expect(screen.getByRole('button', { name: /^100 / })).toHaveTextContent(
      `20% OFFPay ${paid} • Save ${saved}`
    )
    expect(screen.getByRole('button', { name: /^20 / })).toHaveTextContent(
      `Pay ${full}`
    )
    expect(screen.getByPlaceholderText('Minimum 1')).toBeVisible()
  }
)
