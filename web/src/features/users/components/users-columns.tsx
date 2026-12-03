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
import type { ColumnDef } from '@tanstack/react-table'
import { Ban, CalendarPlus, CircleCheck, CircleX, LogIn } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { TimestampCell } from '@/components/activity-time-cell'
import { BadgeCell } from '@/components/data-table'
import { GroupBadge } from '@/components/group-badge'
import { LongText } from '@/components/long-text'
import { StatusBadge } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { getCurrencyDisplay } from '@/lib/currency'
import { formatNumber } from '@/lib/format'
import { useSystemConfigStore } from '@/stores/system-config-store'

import {
  USER_STATUS,
  USER_STATUSES,
  USER_ROLES,
  isUserDeleted,
} from '../constants'
import { getAdminNickname } from '../lib/admin-nickname'
import type { User } from '../types'
import { DataTableRowActions } from './data-table-row-actions'
import { UserDailyQuota } from './user-daily-quota'
import { UserQuotaCell } from './user-quota-cell'
import { useUsers } from './users-provider'

export function useUsersColumns(): ColumnDef<User>[] {
  const { t } = useTranslation()
  const { setOpen, setCurrentRow, triggerRefresh } = useUsers()
  const currencyConfig = useSystemConfigStore((state) => state.config.currency)
  const { meta: currency } = getCurrencyDisplay()
  const quotaUnit = currency.kind === 'tokens' ? t('Tokens') : currency.symbol
  return useMemo<ColumnDef<User>[]>(
    () => [
      {
        id: 'select',
        header: ({ table }) => (
          <Checkbox
            checked={table.getIsAllPageRowsSelected()}
            indeterminate={table.getIsSomePageRowsSelected()}
            onCheckedChange={(value) =>
              table.toggleAllPageRowsSelected(!!value)
            }
            aria-label={t('Select all')}
            className='translate-y-[2px]'
          />
        ),
        cell: ({ row }) => (
          <Checkbox
            checked={row.getIsSelected()}
            onCheckedChange={(value) => row.toggleSelected(!!value)}
            aria-label={t('Select row')}
            className='translate-y-[2px]'
          />
        ),
        enableSorting: false,
        enableHiding: false,
        size: 40,
      },
      {
        accessorKey: 'id',
        header: t('ID'),
        cell: ({ row }) => {
          return (
            <TableId
              value={row.getValue('id') as number}
              className='w-[60px] [font-family:inherit] text-sm'
            />
          )
        },
        size: 80,
        meta: { mobileOrder: 10 },
      },
      {
        accessorKey: 'username',
        header: t('Username'),
        cell: ({ row }) => {
          const username = row.getValue('username') as string
          const displayName = row.original.display_name
          const nickname = getAdminNickname(row.original.remark)

          return (
            <div className='flex min-w-[160px] flex-col gap-1'>
              <div className='flex items-center gap-2'>
                <LongText className='max-w-[140px] text-sm font-normal'>
                  {username}
                </LongText>
                {nickname && nickname !== username && (
                  <Tooltip>
                    <TooltipTrigger
                      render={
                        <StatusBadge
                          variant='success'
                          copyable={false}
                          className='font-normal'
                        />
                      }
                    >
                      <span className='max-w-[110px] truncate'>{nickname}</span>
                    </TooltipTrigger>
                    <TooltipContent>
                      <p className='max-w-64 text-xs [overflow-wrap:anywhere] whitespace-pre-wrap'>
                        {row.original.remark}
                      </p>
                    </TooltipContent>
                  </Tooltip>
                )}
              </div>
              {displayName && displayName !== username && (
                <div
                  data-table-text='secondary'
                  className='text-muted-foreground max-w-[180px] text-xs font-normal'
                >
                  <LongText>{displayName}</LongText>
                </div>
              )}
            </div>
          )
        },
        enableHiding: false,
        size: 220,
        meta: { mobileTitle: true },
      },
      {
        accessorKey: 'status',
        header: t('Status'),
        cell: ({ row }) => {
          const user = row.original
          const requestCount = user.request_count
          let StatusIcon = Ban
          if (isUserDeleted(user)) {
            StatusIcon = CircleX
          } else if (user.status === USER_STATUS.ENABLED) {
            StatusIcon = CircleCheck
          }

          const statusConfig = isUserDeleted(user)
            ? USER_STATUSES[USER_STATUS.DELETED]
            : USER_STATUSES[user.status as keyof typeof USER_STATUSES]

          if (!statusConfig) {
            return null
          }

          return (
            <Tooltip>
              <TooltipTrigger
                render={
                  <span
                    role='img'
                    aria-label={t(statusConfig.labelKey)}
                    tabIndex={0}
                    className='inline-flex cursor-help'
                  />
                }
              >
                <StatusBadge
                  icon={StatusIcon}
                  type='text'
                  variant={
                    isUserDeleted(user) ? 'neutral' : statusConfig.variant
                  }
                  copyable={false}
                  className='p-0'
                />
              </TooltipTrigger>
              <TooltipContent>
                <p>{t(statusConfig.labelKey)}</p>
                <p className='text-xs'>
                  {t('Requests:')} {formatNumber(requestCount)}
                </p>
              </TooltipContent>
            </Tooltip>
          )
        },
        filterFn: (row, id, value) => {
          return value.includes(String(row.getValue(id)))
        },
        enableSorting: false,
        size: 120,
        meta: { mobileBadge: true },
      },
      {
        id: 'quota',
        accessorKey: 'quota',
        header: `${t('Available Balance')} (${quotaUnit})`,
        cell: ({ row }) => {
          const user = row.original
          return (
            <UserQuotaCell
              used={user.used_quota}
              remaining={user.quota}
              subscriptions={user.subscriptions}
              onManageSubscriptions={
                isUserDeleted(user)
                  ? undefined
                  : () => {
                      setCurrentRow(user)
                      setOpen('subscriptions')
                    }
              }
            />
          )
        },
        size: 180,
        minSize: 160,
        meta: { mobileOrder: 40 },
      },
      {
        accessorKey: 'daily_quota',
        header: t('Daily limit'),
        cell: ({ row }) => (
          <UserDailyQuota
            daily={row.original.daily_quota}
            onRetry={triggerRefresh}
          />
        ),
        enableSorting: false,
        size: 190,
        minSize: 170,
        meta: { mobileOrder: 45 },
      },
      {
        accessorKey: 'group',
        header: t('User Group'),
        cell: ({ row }) => {
          const group = row.getValue('group') as string
          return (
            <BadgeCell>
              <GroupBadge group={group} className='font-normal' />
            </BadgeCell>
          )
        },
        filterFn: (row, id, value) => {
          const group = String(
            row.getValue(id) || t('User Group')
          ).toLowerCase()
          const searchValue = String(value).toLowerCase()
          return group.includes(searchValue)
        },
        size: 140,
        meta: { mobileOrder: 30 },
      },
      {
        accessorKey: 'role',
        header: t('Role'),
        cell: ({ row }) => {
          const roleValue = row.getValue('role') as number
          const roleConfig = USER_ROLES[roleValue as keyof typeof USER_ROLES]

          if (!roleConfig) {
            return null
          }

          const RoleIcon = roleConfig.icon
          return (
            <span className='inline-flex items-center gap-2 text-sm'>
              <RoleIcon
                className='text-muted-foreground size-3.5 shrink-0'
                aria-hidden='true'
              />
              {t(roleConfig.labelKey)}
            </span>
          )
        },
        filterFn: (row, id, value) => {
          return value.includes(String(row.getValue(id)))
        },
        enableSorting: false,
        size: 120,
        meta: { mobileOrder: 20 },
      },
      {
        accessorKey: 'created_at',
        header: t('Time'),
        cell: ({ row }) => (
          <div
            data-table-text='secondary'
            className='text-muted-foreground grid gap-y-1 text-xs font-normal'
          >
            {[
              {
                icon: CalendarPlus,
                label: t('Created'),
                timestamp: row.original.created_at ?? 0,
              },
              {
                icon: LogIn,
                label: t('Last Login'),
                timestamp: row.original.last_login_at ?? 0,
              },
            ].map(({ icon: Icon, label, timestamp }) => (
              <div key={label} className='flex items-center gap-2'>
                <Tooltip>
                  <TooltipTrigger
                    render={
                      <span
                        role='img'
                        aria-label={label}
                        tabIndex={0}
                        className='shrink-0'
                      />
                    }
                  >
                    <Icon className='size-3.5' aria-hidden='true' />
                  </TooltipTrigger>
                  <TooltipContent>{label}</TooltipContent>
                </Tooltip>
                <TimestampCell
                  timestamp={timestamp}
                  format='absolute'
                  justNowLabel={t('Just now')}
                />
              </div>
            ))}
          </div>
        ),
        size: 220,
        minSize: 200,
        meta: { mobileHidden: true },
      },
      {
        id: 'actions',
        header: () => t('Actions'),
        cell: ({ row }) => <DataTableRowActions row={row} />,
        meta: { pinned: 'right' as const },
      },
    ],
    // Currency changes can keep the same symbol while updating quota values.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [t, quotaUnit, currencyConfig, setCurrentRow, setOpen, triggerRefresh]
  )
}
