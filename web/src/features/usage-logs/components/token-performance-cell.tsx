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
import { useTranslation } from 'react-i18next'

import { textColorMap } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import type { UsageLog } from '../data/schema'
import { getLogTokenTotals } from '../lib/cache-usage'
import {
  formatFirstResponseTime,
  getFirstResponseTimeColor,
} from '../lib/format'
import { getLongContextBilling } from '../lib/long-context-billing'
import { isDisplayableLogType, isTimingLogType } from '../lib/utils'
import type { LogOtherData } from '../types'
import { CacheHitRing } from './cache-hit-rate'
import { LogDurationPopover } from './log-duration-popover'
import { renderLogMetricTerm } from './log-metric-icons'
import { LogMetricPopover } from './log-metric-popover'
import { LogTokenBreakdown } from './log-token-breakdown'
import { LongContextBillingTag } from './long-context-billing-tag'

const metricGroup =
  'grid auto-rows-[1.15rem] grid-cols-[max-content_max-content] content-center items-center justify-start gap-x-[5px] [&>dt]:text-muted-foreground [&>dd]:justify-self-start [&>dd]:text-start [&>dd]:font-mono [&>dd]:text-xs [&>dd]:font-semibold'

export function TokenPerformanceCell(props: {
  log: UsageLog
  other: LogOtherData | null
  isAdmin?: boolean
  compact?: boolean
}) {
  const { t, i18n } = useTranslation()
  const { log, other } = props
  const timing = log.in_progress || isTimingLogType(log.type)
  if (!isDisplayableLogType(log.type) && !timing) return null

  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const formatCount = (value: number | null) =>
    value == null ? '—' : formatNumber(value, locale)
  const totals = getLogTokenTotals(log, other)
  const progress = log.in_progress ? other?.live_progress : undefined
  const inputKnown =
    (progress?.input_source === 'reported' ||
      progress?.input_source === 'estimated') &&
    Number.isFinite(log.prompt_tokens) &&
    log.prompt_tokens >= 0
  const outputTokens = progress?.output_tokens ?? log.completion_tokens
  const outputKnown =
    (progress?.output_source === 'reported' ||
      progress?.output_source === 'estimated') &&
    Number.isFinite(outputTokens) &&
    outputTokens >= 0
  let liveInput = '—'
  let inputTitle: string | undefined
  let outputTitle: string | undefined
  if (inputKnown) {
    const prefix = progress?.input_source === 'estimated' ? '≈' : ''
    liveInput = `${prefix}${formatCount(log.prompt_tokens)}`
    inputTitle = t(
      progress?.input_source === 'estimated'
        ? 'Estimated usage'
        : 'Reported by upstream'
    )
  }
  if (outputKnown) {
    outputTitle = t(
      progress?.output_source === 'estimated'
        ? 'Estimated usage'
        : 'Reported by upstream'
    )
  }
  const cache = log.in_progress
    ? { total: null, read: null, write: null, percent: null }
    : totals.cache
  const hasTokens = !log.in_progress && totals.hasUsage
  const longContext = log.in_progress ? null : getLongContextBilling(other)
  const metered = log.in_progress ? undefined : other?.metered_usage
  const tokenlessTask =
    !log.in_progress &&
    (other?.is_task === true || metered != null) &&
    !(
      log.prompt_tokens > 0 ||
      log.completion_tokens > 0 ||
      (cache.read ?? 0) > 0 ||
      (cache.write ?? 0) > 0 ||
      (cache.total ?? 0) > 0
    )
  const durationMs = other?.duration_ms
  const hasMeasuredDuration =
    durationMs != null && Number.isFinite(durationMs) && durationMs >= 0
  const measuredElapsed = hasMeasuredDuration ? durationMs / 1000 : log.use_time
  let elapsed = measuredElapsed
  if (log.in_progress) {
    elapsed = -1
    if (
      progress?.elapsed_ms != null &&
      Number.isFinite(progress.elapsed_ms) &&
      progress.elapsed_ms >= 0
    ) {
      elapsed = progress.elapsed_ms / 1000
    }
  }
  let first =
    log.is_stream &&
    other?.frt != null &&
    Number.isFinite(other.frt) &&
    (other.frt > 0 || (other.frt === 0 && hasMeasuredDuration))
      ? other.frt
      : null
  if (
    progress?.first_response_ms != null &&
    Number.isFinite(progress.first_response_ms) &&
    progress.first_response_ms >= 0
  ) {
    first = progress.first_response_ms
  }
  let speed =
    elapsed > 0 && log.completion_tokens > 0
      ? Math.round(log.completion_tokens / elapsed)
      : null
  let output = hasTokens ? formatCount(log.completion_tokens) : '—'
  let speedPrefix = ''
  if (!log.in_progress && totals.outputEstimated) {
    output = totals.output == null ? '—' : `≈${formatCount(totals.output)}`
    outputTitle = t('Estimated usage')
    speedPrefix = '≈'
  }
  if (log.in_progress) {
    speed = null
    if (outputKnown) {
      speedPrefix = progress?.output_source === 'estimated' ? '≈' : ''
      output = `${speedPrefix}${formatCount(outputTokens)}`
      if (
        progress?.output_tps != null &&
        Number.isFinite(progress.output_tps) &&
        progress.output_tps >= 0
      ) {
        speed = Math.round(progress.output_tps)
      }
    }
  }
  const tokenDetails = <LogTokenBreakdown log={log} other={other} />
  const tokenTriggerClass = cn(
    'decoration-muted-foreground/65 h-auto border-0 p-0 font-mono text-xs font-semibold text-inherit underline decoration-dotted underline-offset-4',
    props.compact
      ? 'min-h-6 min-w-6 max-w-full [overflow-wrap:anywhere] whitespace-normal'
      : 'after:absolute after:inset-0'
  )
  const compactGroup =
    props.compact &&
    'contents [&>dd]:min-w-0 [&>dd]:max-w-full [&>dd]:[overflow-wrap:anywhere] [&>dd]:whitespace-normal'
  return (
    <div
      className={cn(
        'grid items-stretch gap-x-1.5 whitespace-nowrap text-[11px] leading-tight tabular-nums',
        props.compact
          ? 'w-full grid-cols-[repeat(4,0.875rem_minmax(0,1fr))] gap-y-1 @max-[20rem]/log-card:grid-cols-[repeat(3,0.875rem_minmax(0,1fr))]'
          : 'mx-auto w-max max-w-full grid-cols-[minmax(5.5rem,max-content)_minmax(6.25rem,max-content)_minmax(5.5rem,max-content)]'
      )}
    >
      {metered ? (
        <div
          className={cn(
            'flex flex-col justify-center',
            props.compact && 'col-span-full'
          )}
        >
          <span className='font-mono text-xs font-semibold'>
            {formatCount(metered.count)} {t(metered.unit)}
          </span>
          {other?.metered_usage_estimated && (
            <span className='text-muted-foreground'>
              {t('Estimated usage')}
            </span>
          )}
        </div>
      ) : (
        !tokenlessTask && (
          <dl className={cn(metricGroup, 'relative', compactGroup)}>
            {renderLogMetricTerm('Total input tokens', t)}
            <dd className='inline-flex items-center gap-0.5 text-emerald-700 dark:text-emerald-300'>
              {log.in_progress && <span title={inputTitle}>{liveInput}</span>}
              {!log.in_progress &&
                (hasTokens ? (
                  <LogMetricPopover
                    label={t('Token Breakdown')}
                    trigger={
                      <Button
                        variant='link'
                        size='xs'
                        aria-label={t('Token Breakdown')}
                        className={tokenTriggerClass}
                      >
                        {formatCount(cache.total)}
                      </Button>
                    }
                  >
                    {tokenDetails}
                  </LogMetricPopover>
                ) : (
                  '—'
                ))}
              {longContext && (
                <span className='relative z-10 inline-flex'>
                  <LongContextBillingTag billing={longContext} />
                </span>
              )}
            </dd>
            {renderLogMetricTerm('Output Tokens', t)}
            <dd
              className='text-blue-700 dark:text-blue-300'
              title={outputTitle}
            >
              {totals.outputEstimated && !log.in_progress ? (
                <LogMetricPopover
                  label={t('Estimated usage')}
                  trigger={
                    <Button
                      variant='link'
                      size='xs'
                      aria-label={t('Estimated usage')}
                      className={cn(
                        tokenTriggerClass,
                        'relative z-10 after:hidden'
                      )}
                    >
                      {output}
                    </Button>
                  }
                >
                  {tokenDetails}
                </LogMetricPopover>
              ) : (
                output
              )}
            </dd>
          </dl>
        )
      )}
      {!metered && !tokenlessTask && (
        <dl
          className={cn(metricGroup, 'relative border-s ps-2.5', compactGroup)}
        >
          {renderLogMetricTerm('Cache read tokens', t)}
          <dd>
            {hasTokens ? (
              <LogMetricPopover
                label={t('Token Breakdown')}
                trigger={
                  <Button
                    variant='link'
                    size='xs'
                    aria-label={`${t('Cache read tokens')} · ${t('Token Breakdown')}`}
                    className={tokenTriggerClass}
                  >
                    {formatCount(cache.read)}
                  </Button>
                }
              >
                {tokenDetails}
              </LogMetricPopover>
            ) : (
              '—'
            )}
          </dd>
          {renderLogMetricTerm('Cache write tokens', t)}
          <dd>{formatCount(cache.write)}</dd>
          {renderLogMetricTerm('Cache hit rate', t)}
          <dd>
            <CacheHitRing percent={cache.percent} />
          </dd>
        </dl>
      )}
      {timing && (
        <dl
          className={cn(
            metricGroup,
            'border-s ps-2.5',
            (metered || tokenlessTask) && !props.compact && 'col-start-3',
            tokenlessTask && !metered && 'border-0 ps-0',
            compactGroup
          )}
        >
          {(!tokenlessTask || first != null) && (
            <>
              {renderLogMetricTerm('Time to first token', t)}
              <dd
                className={
                  first != null
                    ? textColorMap[getFirstResponseTimeColor(first / 1000)]
                    : 'text-muted-foreground'
                }
              >
                {first != null ? formatFirstResponseTime(first) : '—'}
              </dd>
            </>
          )}
          {renderLogMetricTerm('Total time', t)}
          <dd>
            {log.in_progress &&
              elapsed >= 0 &&
              formatFirstResponseTime(elapsed * 1000)}
            {!log.in_progress && elapsed >= 0 && (
              <LogDurationPopover
                log={log}
                other={other}
                isAdmin={props.isAdmin === true}
              />
            )}
            {elapsed < 0 && '—'}
          </dd>
          {!tokenlessTask && (
            <>
              {renderLogMetricTerm('Output speed', t)}
              <dd className='text-sky-700 dark:text-sky-300'>
                {speed != null
                  ? `${speedPrefix}${formatCount(speed)} t/s`
                  : '—'}
              </dd>
            </>
          )}
        </dl>
      )}
    </div>
  )
}
