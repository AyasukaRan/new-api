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

import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { formatTimestampToDate } from '@/lib/format'

import type { PerformanceMonitoring } from './types'

export function MonitoringScope(props: { monitoring?: PerformanceMonitoring }) {
  const { t } = useTranslation()
  const monitoring = props.monitoring
  if (!monitoring) return null
  const coverage = monitoring.coverage
  let availability = ''
  if (coverage.state === 'partial') {
    availability = t('Some monitored nodes are unavailable.')
  } else if (coverage.state === 'none') {
    availability = t('No monitored nodes are available.')
  }
  const detail = coverage.nodes.map(
    (node) => `${node.node} · ${node.up ? t('Online') : t('Offline')}`
  )
  if (monitoring.models_truncated) {
    detail.push(t('Model series limit reached'))
  }
  if (coverage.observed_from != null || coverage.observed_until != null) {
    const from =
      coverage.observed_from != null
        ? formatTimestampToDate(coverage.observed_from)
        : '—'
    const until =
      coverage.observed_until != null
        ? formatTimestampToDate(coverage.observed_until)
        : '—'
    detail.push(`${t('Time range')}: ${from} – ${until}`)
  }
  return (
    <Tooltip>
      <TooltipTrigger
        render={<span tabIndex={0} className='inline-flex flex-wrap gap-x-1' />}
      >
        <span>{t('All nodes')}</span>
        {monitoring.approximate && <span>· {t('Sampled estimates')}</span>}
        {availability && (
          <span className='text-amber-600 dark:text-amber-400'>
            · {availability}
          </span>
        )}
      </TooltipTrigger>
      <TooltipContent className='whitespace-pre-line'>
        {detail.join('\n')}
      </TooltipContent>
    </Tooltip>
  )
}
