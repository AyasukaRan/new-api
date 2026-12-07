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
import type { UsageLog } from '../data/schema'
import type { LogOtherData } from '../types'

function count(value?: number): number | null {
  return value != null && Number.isFinite(value) && value >= 0 ? value : null
}

export function getLogCacheUsage(
  promptTokens: number,
  other: LogOtherData | null
) {
  const read = count(other?.cache_tokens)
  const shortWrite = count(other?.cache_creation_tokens_5m)
  const longWrite = count(other?.cache_creation_tokens_1h)
  const splitWrite =
    shortWrite == null && longWrite == null
      ? null
      : (shortWrite ?? 0) + (longWrite ?? 0)
  const writes = [
    count(other?.cache_write_tokens),
    count(other?.cache_creation_tokens),
    splitWrite,
  ].filter((value): value is number => value != null)
  // Twelve-hour tokens are a subset of cache writes; never add them again.
  const write = writes.length ? Math.max(...writes) : null
  const separateCache =
    other?.usage_semantic === 'anthropic' ||
    (!other?.usage_semantic && (other?.claude || (splitWrite ?? 0) > 0))
  const reportedTotal = count(other?.input_tokens_total)
  let total = reportedTotal
  if (total == null || total === 0) {
    total = count(promptTokens)
    if (total != null && separateCache) {
      total += (read ?? 0) + (write ?? 0)
    }
  }
  const percent =
    total != null &&
    total > 0 &&
    read != null &&
    read <= total &&
    count(promptTokens) != null
      ? (100 * read) / total
      : null
  // Anthropic reports ordinary input separately. Text settlement always logs
  // cache_ratio and cache_tokens, but omits a zero normalized write count.
  const recordedTextUsage = other?.cache_ratio != null && read != null
  let uncached = separateCache ? count(promptTokens) : null
  if (
    total != null &&
    read != null &&
    (write != null || recordedTextUsage || read === total)
  ) {
    uncached = count(total - read - (write ?? 0))
  }
  // With separate Anthropic input, missing cache counts can make the
  // historical fallback only a subtotal. Do not use it as a chart denominator.
  const completeTotal =
    !separateCache ||
    (reportedTotal ?? 0) > 0 ||
    (read != null && write != null)
  return { total, read, write, percent, uncached, completeTotal }
}

export function getLogTokenTotals(
  log: Pick<UsageLog, 'prompt_tokens' | 'completion_tokens'>,
  other: LogOtherData | null
) {
  const outputEstimated = other?.usage_estimate_scope === 'received_output'
  const cache = outputEstimated
    ? {
        total: null,
        read: null,
        write: null,
        percent: null,
        uncached: null,
        completeTotal: false,
      }
    : getLogCacheUsage(log.prompt_tokens, other)
  const completion = log.completion_tokens
  const hasUsage =
    outputEstimated ||
    log.prompt_tokens > 0 ||
    completion > 0 ||
    other?.input_tokens_total != null ||
    cache.read != null ||
    cache.write != null ||
    other?.reasoning_tokens != null
  const output =
    hasUsage && Number.isSafeInteger(completion) && completion >= 0
      ? completion
      : null
  const total =
    cache.completeTotal &&
    cache.total != null &&
    output != null &&
    Number.isSafeInteger(cache.total + output)
      ? cache.total + output
      : null
  return { cache, output, total, hasUsage, outputEstimated }
}
