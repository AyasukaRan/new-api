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
import { formatLogQuota, formatTimestampToDate } from '@/lib/format'

import type { UsageLog } from '../data/schema'
import type { LogSource } from '../types'
import {
  getLogCostEstimate,
  getLogFreeQuota,
  isViolationFeeLog,
  logTokenName,
  parseLogOther,
  renderLogContent,
} from './format'
import {
  getLogTypeConfig,
  isDisplayableLogType,
  isTimingLogType,
} from './utils'

type Translate = (key: string, options?: Record<string, unknown>) => string

/**
 * Column titles of the exported log file. User and channel columns are only
 * in the administrator view, matching the log table.
 */
export function getLogCsvHeader(
  isAdmin: boolean,
  t: Translate,
  source: LogSource = 'usage'
): string[] {
  return [
    t('Time'),
    t('Type'),
    ...(isAdmin ? [t('User')] : []),
    t('Token'),
    t('Group'),
    t('Model'),
    ...(isAdmin ? [t('Channel')] : []),
    t('Stream'),
    t('Input Tokens'),
    t('Output Tokens'),
    t('Cache Read'),
    t('Cache Write'),
    t('Cost'),
    ...(source !== 'test'
      ? [t('Free allowance deduction'), t('Wallet charge')]
      : []),
    ...(isAdmin && source !== 'test'
      ? [t('Revenue'), t('Upstream cost'), t('Gross profit')]
      : []),
    t('Duration'),
    t('IP'),
    t('Request ID'),
    t('Details'),
  ]
}

/** One log as the cells under getLogCsvHeader, shown as in the log table. */
export function getLogCsvRow(
  log: UsageLog,
  isAdmin: boolean,
  t: Translate,
  source: LogSource = 'usage'
): string[] {
  const other = parseLogOther(log.other ?? '')
  const outputEstimated = other?.usage_estimate_scope === 'received_output'
  const outputPrefix = outputEstimated ? '≈' : ''
  const usage = isDisplayableLogType(log.type)
  const showCost = isAdmin && source !== 'test'
  const billable = log.type === 2 && !isViolationFeeLog(other)
  const freeQuota = billable ? getLogFreeQuota(other, log.quota ?? 0) : 0
  const cost = showCost && billable ? getLogCostEstimate(other) : null
  const cacheWrite =
    (other?.cache_creation_tokens_5m ?? 0) +
      (other?.cache_creation_tokens_1h ?? 0) ||
    other?.cache_creation_tokens ||
    0
  let channel = ''
  if (log.channel) {
    channel = log.channel_name
      ? `#${log.channel} ${log.channel_name}`
      : `#${log.channel}`
  }
  let costCells: string[] = []
  if (showCost) {
    costCells = ['', '', '']
    if (billable) {
      costCells = [
        formatLogQuota(Math.max(0, (log.quota ?? 0) - freeQuota)),
        cost ? formatLogQuota(cost.cost_quota) : t('Not recorded'),
        cost ? formatLogQuota(cost.profit_quota) : t('Not recorded'),
      ]
    }
  }
  return [
    formatTimestampToDate(log.created_at),
    t(getLogTypeConfig(log.type, 'usage', other).label),
    ...(isAdmin ? [log.username ?? ''] : []),
    logTokenName(log, t),
    log.group ?? '',
    log.model_name ?? '',
    ...(isAdmin ? [channel] : []),
    usage ? t(log.is_stream ? 'Yes' : 'No') : '',
    usage && !outputEstimated ? String(log.prompt_tokens ?? 0) : '',
    usage ? `${outputPrefix}${log.completion_tokens ?? 0}` : '',
    usage && !outputEstimated ? String(other?.cache_tokens ?? 0) : '',
    usage && !outputEstimated ? String(cacheWrite) : '',
    usage ? formatLogQuota(log.quota ?? 0) : '',
    ...(source !== 'test'
      ? [
          billable ? formatLogQuota(freeQuota) : '',
          billable && other?.billing_source !== 'subscription'
            ? formatLogQuota(Math.max(0, (log.quota ?? 0) - freeQuota))
            : '',
        ]
      : []),
    ...costCells,
    isTimingLogType(log.type) ? `${log.use_time ?? 0}s` : '',
    log.ip ?? '',
    log.request_id ?? '',
    renderLogContent(other, t) ?? log.content ?? '',
  ]
}

/**
 * A CSV line with every cell quoted. Text a spreadsheet would run as a
 * formula gets a leading apostrophe, since logs carry user-entered names.
 */
export function toCsvLine(cells: string[]): string {
  const quoted = cells.map((cell) => {
    const text =
      /^[=+\-@\t\r]/.test(cell) && !/^-?\d+(\.\d+)?$/.test(cell)
        ? `'${cell}`
        : cell
    return `"${text.replaceAll('"', '""')}"`
  })
  return `${quoted.join(',')}\r\n`
}

/** Save CSV lines as a UTF-8 file that spreadsheet apps open correctly. */
export function downloadCsv(filename: string, lines: string[]): void {
  const blob = new Blob(['\uFEFF', ...lines], {
    type: 'text/csv;charset=utf-8',
  })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  anchor.click()
  URL.revokeObjectURL(url)
}
