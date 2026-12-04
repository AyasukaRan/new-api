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
import { Link, useLocation } from '@tanstack/react-router'
import { lazy, Suspense, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Main } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import type { DashboardAnalyticsScope } from '@/features/dashboard/types'

const Dashboard = lazy(() =>
  import('new-api-native-grafana-dashboard').then((module) =>
    module.loadNativeDashboard()
  )
)

const Analytics = lazy(() =>
  import('@/features/dashboard/components/unified-dashboard-analytics').then(
    (module) => ({ default: module.UnifiedDashboardAnalytics })
  )
)

export function NativeDashboardPage() {
  const { t } = useTranslation()
  const hash = useLocation({ select: (location) => location.hash })
  const [scope, setScope] = useState<DashboardAnalyticsScope>()
  const sections = [
    { id: 'monitoring', title: t('Dashboard') },
    { id: 'models', title: t('Model Call Analytics') },
    { id: 'users', title: t('User Analytics') },
    { id: 'flow', title: t('Flow') },
    { id: 'origins', title: t('Request origins') },
  ]
  const ready = scope != null
  useEffect(() => {
    if (
      !ready ||
      !['monitoring', 'models', 'users', 'flow', 'origins'].includes(hash)
    ) {
      return
    }
    const page = document.querySelector('#unified-dashboard')
    if (!page) return
    const scrollToSection = () => {
      const section = page.querySelector<HTMLElement>(`#${hash}`)
      if (!section) return false
      section.scrollIntoView({ block: 'start' })
      return true
    }
    const observer = new MutationObserver(() => {
      if (scrollToSection()) observer.disconnect()
    })
    const frame = requestAnimationFrame(() => {
      if (!scrollToSection()) {
        observer.observe(page, { childList: true, subtree: true })
      }
    })
    return () => {
      cancelAnimationFrame(frame)
      observer.disconnect()
    }
  }, [hash, ready])
  return (
    <Main id='unified-dashboard' className='overflow-auto'>
      {!scope?.editing && (
        <nav
          aria-label={t('Dashboard')}
          className='bg-background sticky top-0 z-20 flex shrink-0 flex-wrap gap-1 border-b px-4 py-2'
        >
          {sections.map((section) => (
            <Button
              key={section.id}
              variant='ghost'
              size='sm'
              render={
                <Link
                  to='/dashboard/$section'
                  params={{ section: 'custom' }}
                  search={(previous) => previous}
                  hash={section.id}
                  aria-current={hash === section.id ? 'location' : undefined}
                  onClick={() =>
                    document
                      .querySelector(`#${section.id}`)
                      ?.scrollIntoView({ block: 'start' })
                  }
                />
              }
            >
              {section.title}
            </Button>
          ))}
        </nav>
      )}
      <div id='monitoring' className='min-w-0 shrink-0 scroll-mt-14'>
        <Suspense fallback={<LoadingState />}>
          <Dashboard onScopeChange={setScope} />
        </Suspense>
      </div>
      {scope && !scope.editing && (
        <Suspense fallback={<LoadingState />}>
          <Analytics scope={scope} />
        </Suspense>
      )}
    </Main>
  )
}
