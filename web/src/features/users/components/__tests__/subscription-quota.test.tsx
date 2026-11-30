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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { formatQuotaWithCurrency } from '@/lib/currency'

import { UserQuotaCell } from '../user-quota-cell'

const subscription = {
  id: 11,
  plan_id: 3,
  plan_title: 'Daily plan',
  amount_used: 250000,
  amount_total: 1000000,
  next_reset_time: 2100086400,
  last_reset_time: 2100000000,
  end_time: 2200000000,
}

it('keeps long subscription details out of the row and shows their active count with an empty wallet', () => {
  render(
    <UserQuotaCell
      used={0}
      remaining={0}
      subscriptions={[
        {
          ...subscription,
          plan_title: 'A very long daily subscription plan',
          free_allowance: true,
          applicable_models: 'model-a,model-b,model-c',
        },
      ]}
    />
  )
  expect(
    screen.getByRole('img', { name: 'Active subscriptions: 1' })
  ).toHaveTextContent('1')
  expect(
    screen.queryByText('A very long daily subscription plan')
  ).not.toBeInTheDocument()
  expect(screen.queryByText('Next reset')).not.toBeInTheDocument()
  expect(screen.queryByText('model-a,model-b,model-c')).not.toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'Available Balance 0; Used amount 0' })
  ).toBeVisible()
})

it('distinguishes no active subscriptions from unavailable subscription data', () => {
  const view = render(
    <UserQuotaCell used={0} remaining={0} subscriptions={[]} />
  )
  expect(
    screen.getByRole('img', { name: 'No active subscriptions' })
  ).toHaveTextContent('0')
  expect(
    screen.getByRole('img', { name: 'No active subscriptions' })
  ).toHaveClass('text-muted-foreground')
  view.rerender(<UserQuotaCell used={0} remaining={0} />)
  expect(
    screen.getByRole('img', { name: 'Subscription usage unavailable' })
  ).toHaveTextContent('—')
  expect(
    screen.queryByRole('img', { name: 'No active subscriptions' })
  ).not.toBeInTheDocument()
})

it('opens the existing complete management view from the compact subscription count by keyboard', async () => {
  const manage = vi.fn()
  render(
    <UserQuotaCell
      used={0}
      remaining={0}
      onManageSubscriptions={manage}
      subscriptions={[
        subscription,
        { ...subscription, id: 12, plan_title: 'Weekly plan' },
        { ...subscription, id: 13, plan_title: 'Monthly plan' },
      ]}
    />
  )
  expect(screen.queryByText('Weekly plan')).not.toBeInTheDocument()
  expect(screen.queryByText('Monthly plan')).not.toBeInTheDocument()
  const button = screen.getByRole('button', {
    name: 'Manage Subscriptions: Active subscriptions: 3',
  })
  expect(button).toHaveTextContent('3')
  button.focus()
  await userEvent.keyboard('{Enter}')
  expect(manage).toHaveBeenCalledOnce()
  expect(screen.queryByText('+1 more subscriptions')).not.toBeInTheDocument()
})

it('shows wallet balance without deriving a wallet total from mixed cumulative usage', () => {
  render(<UserQuotaCell used={500000} remaining={1000000} subscriptions={[]} />)
  expect(
    screen.getByText(formatQuotaWithCurrency(1000000, { showSymbol: false }))
  ).toBeVisible()
  expect(
    screen.queryByText(formatQuotaWithCurrency(1500000, { showSymbol: false }))
  ).not.toBeInTheDocument()
  expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
})
