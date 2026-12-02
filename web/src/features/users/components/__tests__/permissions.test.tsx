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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import type { User, UserGroupAccess } from '../../types'
import { UsersMutateDrawer } from '../users-mutate-drawer'
import { UsersProvider } from '../users-provider'

const target: User = {
  id: 2,
  username: 'managed-admin',
  display_name: 'Managed admin',
  role: 10,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
}
const label = "View other accounts' audit logs"
const description =
  'View audit records from user and admin roles. Root records are always excluded.'

function renderPermissions(
  viewerRole: number,
  allowed?: boolean,
  dailyQuotaLimit?: number,
  groupAccess?: UserGroupAccess
) {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'operator', role: viewerRole })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/authz/catalog') {
      return {
        data: {
          success: true,
          data: {
            resources: [
              {
                resource: 'audit',
                label_key: 'Audit Logs',
                actions: [
                  {
                    action: 'read',
                    label_key: label,
                    description_key: description,
                  },
                ],
              },
            ],
            roles: [{ key: 'admin', grants: { audit: { read: false } } }],
          },
        },
      }
    }
    if (url === '/api/group/') {
      return { data: { success: true, data: ['default', 'vip', 'auto'] } }
    }
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope: 'admin.user.update',
            methods: [{ method: '2fa', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: {
          ...target,
          daily_quota_limit: dailyQuotaLimit,
          group_access: groupAccess,
          admin_permissions:
            allowed === undefined ? {} : { audit: { read: allowed } },
        },
      },
    }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <UsersMutateDrawer
          open
          onOpenChange={() => undefined}
          currentRow={target}
        />
      </UsersProvider>
    </QueryClientProvider>
  )
  return get
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
})

it('waits for the current account detail before enabling edits to group access', async () => {
  renderPermissions(100, true, undefined, { mode: 'inherit', groups: [] })
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
  expect(
    screen.queryByRole('combobox', { name: 'Group access' })
  ).not.toBeInTheDocument()
  await screen.findByRole('combobox', { name: 'Group access' })
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeEnabled()
})

it.each(['inherit', 'restricted', 'empty'] as const)(
  'root can save %s group access after verification without changing other permissions',
  async (nextMode) => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    vi.spyOn(api, 'post').mockResolvedValue({
      data: {
        success: true,
        data: {
          proof_token: 'group-proof',
          expires_at: Math.floor(Date.now() / 1000) + 60,
          method: '2fa',
          scope: 'admin.user.update',
        },
      },
    })
    renderPermissions(100, true, undefined, {
      mode: 'restricted',
      groups: ['vip'],
    })
    const mode = await screen.findByRole('combobox', { name: 'Group access' })
    expect(screen.getByLabelText('Allowed groups')).toBeVisible()
    if (nextMode === 'inherit') {
      await userEvent.click(mode)
      await userEvent.click(
        await screen.findByRole('option', { name: 'Follow group settings' })
      )
      expect(screen.queryByLabelText('Allowed groups')).not.toBeInTheDocument()
    } else {
      await userEvent.click(screen.getByLabelText('Allowed groups'))
      expect(
        screen.queryByRole('option', { name: 'auto' })
      ).not.toBeInTheDocument()
      await userEvent.click(
        await screen.findByRole('option', {
          name: nextMode === 'empty' ? 'vip' : 'default',
        })
      )
      await userEvent.keyboard('{Escape}')
    }
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(put).not.toHaveBeenCalled()
    await userEvent.type(
      await screen.findByLabelText('Authenticator code or backup code'),
      '123456'
    )
    await userEvent.click(screen.getByRole('button', { name: 'Verify' }))
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/user/',
        expect.objectContaining({
          id: 2,
          group_access: {
            mode: nextMode === 'inherit' ? 'inherit' : 'restricted',
            groups: nextMode === 'restricted' ? ['default', 'vip'] : [],
          },
        }),
        expect.objectContaining({
          headers: { 'X-Security-Proof': 'group-proof' },
          singleUseAuthorization: true,
        })
      )
    )
    expect(put.mock.calls[0][1]).not.toHaveProperty('admin_permissions')
  }
)

it('ordinary administrators cannot edit account group restrictions', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  renderPermissions(10, undefined, undefined, {
    mode: 'restricted',
    groups: ['vip'],
  })
  await screen.findByDisplayValue('Managed admin')
  expect(
    screen.queryByRole('combobox', { name: 'Group access' })
  ).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalled())
  expect(put.mock.calls[0][1]).not.toHaveProperty('group_access')
})

it.each([undefined, true])(
  'root can save an audit grant or revocation after step-up verification (previous=%s)',
  async (allowed) => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    vi.spyOn(api, 'post').mockResolvedValue({
      data: {
        success: true,
        data: {
          proof_token: 'update-proof',
          method: '2fa',
          scope: 'admin.user.update',
          expires_at: Math.floor(Date.now() / 1000) + 60,
        },
      },
    })
    renderPermissions(100, allowed)
    await screen.findByDisplayValue('Managed admin')
    const toggle = await screen.findByRole('button', { name: label })
    await waitFor(() =>
      expect(toggle).toHaveAttribute('aria-pressed', String(!!allowed))
    )
    expect(toggle).toHaveAccessibleDescription(description)
    await userEvent.click(toggle)
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    // The permission matrix changed, so the save waits for verification.
    expect(put).not.toHaveBeenCalled()
    await userEvent.type(
      await screen.findByLabelText('Authenticator code or backup code'),
      '123456'
    )
    await userEvent.click(screen.getByRole('button', { name: 'Verify' }))
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/user/',
        expect.objectContaining({
          id: 2,
          admin_permissions: { audit: { read: !allowed } },
        }),
        expect.objectContaining({
          headers: { 'X-Security-Proof': 'update-proof' },
          singleUseAuthorization: true,
        })
      )
    )
  }
)

it('root saving an administrator without changing permissions or password does not verify', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const get = renderPermissions(100, true, undefined, {
    mode: 'restricted',
    groups: ['vip'],
  })
  const displayName = await screen.findByDisplayValue('Managed admin')
  await userEvent.clear(displayName)
  await userEvent.type(displayName, 'Renamed admin')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/user/',
      expect.objectContaining({ id: 2, display_name: 'Renamed admin' }),
      {}
    )
  )
  expect(put.mock.calls[0][1]).not.toHaveProperty('admin_permissions')
  expect(put.mock.calls[0][1]).not.toHaveProperty('daily_quota_limit')
  expect(put.mock.calls[0][1]).not.toHaveProperty('group_access')
  expect(get).not.toHaveBeenCalledWith('/api/verify/methods', expect.anything())
})

it('admin cannot edit the audit permission even when the catalog is available', async () => {
  renderPermissions(10)
  await screen.findByDisplayValue('Managed admin')
  expect(screen.queryByRole('button', { name: label })).not.toBeInTheDocument()
})

it.each([
  ['CNY', 7, '14', 1_000_000],
  ['USD', 1, '2', 1_000_000],
  ['TOKENS', 500_000, '750000', 750_000],
] as const)(
  'saves the daily billing limit in quota units from %s display amounts',
  async (quotaDisplayType, initialAmount, inputAmount, expectedQuota) => {
    useSystemConfigStore.getState().setConfig({
      currency: {
        ...DEFAULT_CURRENCY_CONFIG,
        quotaDisplayType,
        quotaPerUnit: 500_000,
        usdExchangeRate: 7,
      },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    renderPermissions(100, true, 500_000)
    const input = await screen.findByRole('spinbutton', {
      name: /Daily billing limit/,
    })
    await waitFor(() => expect(input).toHaveValue(initialAmount))
    await userEvent.clear(input)
    await userEvent.type(input, inputAmount)
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/user/',
        expect.objectContaining({ id: 2, daily_quota_limit: expectedQuota }),
        {}
      )
    )
    expect(put.mock.calls[0][1]).not.toHaveProperty('quota')
  }
)

it('sends an explicit zero to disable a daily limit and describes the billing boundary', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  renderPermissions(100, true, 500_000)
  const input = await screen.findByRole('spinbutton', {
    name: /Daily billing limit/,
  })
  await waitFor(() => expect(input).not.toHaveValue(0))
  expect(input).toHaveAccessibleDescription(
    '0 = unlimited. Includes subscription and free-allowance usage. Resets at 00:00 Beijing time; in-flight requests may settle above the limit.'
  )
  await userEvent.clear(input)
  await userEvent.type(input, '0')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/user/',
      expect.objectContaining({ daily_quota_limit: 0 }),
      {}
    )
  )
})

it('hides the daily limit input for a non-administrator and omits it from ordinary edits', async () => {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  renderPermissions(1, undefined, 500_000)
  const name = await screen.findByDisplayValue('Managed admin')
  expect(
    screen.queryByRole('spinbutton', { name: /Daily billing limit/ })
  ).not.toBeInTheDocument()
  await userEvent.clear(name)
  await userEvent.type(name, 'Renamed')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalled())
  expect(put.mock.calls[0][1]).not.toHaveProperty('daily_quota_limit')
  expect(put.mock.calls[0][1]).not.toHaveProperty('group_access')
})
