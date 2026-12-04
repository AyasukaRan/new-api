import { Eye, EyeOff } from 'lucide-react'
import {
  lazy,
  Suspense,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { ROLE } from '@/lib/roles'
import type { TimeGranularity } from '@/lib/time'
import { useAuthStore } from '@/stores/auth-store'

import { buildQueryParams } from '../lib/filters'
import type { DashboardAnalyticsScope, DashboardFilters } from '../types'

const FlowCharts = lazy(() =>
  import('./flow/flow-charts').then((module) => ({
    default: module.FlowCharts,
  }))
)
const RequestOriginMap = lazy(() =>
  import('./overview/request-origin-map').then((module) => ({
    default: module.RequestOriginMap,
  }))
)

// Keep mounted after the first visit so scrolling preserves chart selections.
function AnalyticsSection(props: {
  id: string
  title: string
  actions?: ReactNode
  description?: string
  children: ReactNode
}) {
  const element = useRef<HTMLElement>(null)
  const [visible, setVisible] = useState(false)
  useEffect(() => {
    const target = element.current
    if (!target) return
    if (typeof IntersectionObserver === 'undefined') {
      setVisible(true)
      return
    }
    const observer = new IntersectionObserver(([entry]) => {
      if (!entry?.isIntersecting) return
      setVisible(true)
      observer.disconnect()
    })
    observer.observe(target)
    return () => observer.disconnect()
  }, [])
  return (
    <section
      ref={element}
      id={props.id}
      aria-label={props.title}
      className='min-h-80 min-w-0 scroll-mt-20 space-y-3'
    >
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div>
          <h2 className='text-base font-semibold'>{props.title}</h2>
          {props.description && (
            <p className='text-muted-foreground text-xs'>{props.description}</p>
          )}
        </div>
        {props.actions}
      </div>
      {visible && (
        <Suspense fallback={<Skeleton className='h-72 w-full' />}>
          {props.children}
        </Suspense>
      )}
    </section>
  )
}

export function UnifiedDashboardAnalytics(props: {
  scope: DashboardAnalyticsScope
}) {
  const { t } = useTranslation()
  const role = useAuthStore((state) => state.auth.user?.role)
  const [sensitiveVisible, setSensitiveVisible] = useState(true)
  const range = useMemo(
    () => ({
      start_timestamp: Math.floor(props.scope.from / 1000),
      end_timestamp: Math.floor(props.scope.to / 1000),
    }),
    [props.scope.from, props.scope.to]
  )
  const granularity: TimeGranularity =
    props.scope.to - props.scope.from > 7 * 86400_000 ? 'day' : 'hour'
  const username = props.scope.users[0]
  const filters = useMemo<DashboardFilters>(
    () => ({
      start_timestamp: new Date(props.scope.from),
      end_timestamp: new Date(props.scope.to),
      time_granularity: granularity,
      username,
    }),
    [props.scope.from, props.scope.to, granularity, username]
  )
  const params = useMemo(
    () => buildQueryParams(range, filters),
    [range, filters]
  )
  if (!role || role < ROLE.ADMIN || props.scope.editing) return null

  let unsupported: string | undefined
  if (props.scope.users.length > 1) {
    unsupported = t(
      'Multiple users are not supported by these reports. Select one user or all users.'
    )
  } else if (
    props.scope.models.length ||
    props.scope.groups.length ||
    props.scope.channels.length ||
    props.scope.nodes.length
  ) {
    unsupported = t(
      'These reports support all users or one user. Clear the other dashboard filters to view them.'
    )
  } else if (
    !Number.isFinite(props.scope.from) ||
    !Number.isFinite(props.scope.to) ||
    props.scope.to <= props.scope.from
  ) {
    unsupported = t('Invalid time range')
  }
  const unavailable = unsupported ? (
    <EmptyState
      title={t('Unavailable')}
      description={unsupported}
      className='min-h-40'
      bordered
    />
  ) : null
  return (
    <div className='space-y-6 px-4 pb-6'>
      <AnalyticsSection
        id='flow'
        title={t('Flow')}
        actions={
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  variant='ghost'
                  size='icon'
                  aria-label={
                    sensitiveVisible
                      ? t('Hide sensitive data')
                      : t('Show sensitive data')
                  }
                  onClick={() => setSensitiveVisible((value) => !value)}
                />
              }
            >
              {sensitiveVisible ? (
                <Eye className='size-4' />
              ) : (
                <EyeOff className='size-4' />
              )}
            </TooltipTrigger>
            <TooltipContent>
              {sensitiveVisible
                ? t('Hide sensitive data')
                : t('Show sensitive data')}
            </TooltipContent>
          </Tooltip>
        }
      >
        <FlowCharts
          scope={props.scope}
          filters={filters}
          sensitiveVisible={sensitiveVisible}
          showFinancialSummary={false}
        />
      </AnalyticsSection>
      <AnalyticsSection id='origins' title={t('Request origins')}>
        {unavailable ?? <RequestOriginMap params={params} />}
      </AnalyticsSection>
    </div>
  )
}
