import { redirect } from '@tanstack/react-router'
import { act, cleanup, render, screen } from '@testing-library/react'
import { t } from 'i18next'
import type { ReactElement } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import {
  DASHBOARD_SECTION_IDS,
  getDashboardSectionNavItems,
} from '@/features/dashboard/section-registry'
import { Route } from '@/routes/_authenticated/dashboard/$section'
import { useAuthStore } from '@/stores/auth-store'

const navigation = vi.hoisted(() => ({ redirects: [] as unknown[] }))
vi.mock('@/features/dashboard', () => ({
  Dashboard: () => <div>Overview</div>,
}))
vi.mock('@/features/native-dashboard', () => ({
  NativeDashboardPage: () => <div>Native route</div>,
}))
vi.mock('@tanstack/react-router', () => ({
  createFileRoute: () => (options: object) => ({
    ...options,
    useParams: () => ({ section: 'custom' }),
  }),
  redirect: vi.fn((value: unknown) => value),
  Navigate: (props: unknown) => {
    navigation.redirects.push(props)
    return null
  },
}))

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
  navigation.redirects = []
  vi.mocked(redirect).mockClear()
})

it.each(['custom', 'models', 'flow', 'users'])(
  'redirects a member before loading the %s dashboard route',
  (section) => {
    useAuthStore.getState().auth.setUser({ id: 1, username: 'member', role: 1 })
    const beforeLoad = (
      Route as unknown as {
        beforeLoad: (context: { params: { section: string } }) => void
      }
    ).beforeLoad
    expect(() => beforeLoad({ params: { section } })).toThrow(
      expect.objectContaining({
        to: '/dashboard/$section',
        params: { section: 'overview' },
      })
    )
  }
)

it.each(['models', 'flow', 'users'])(
  'replaces the old administrator %s route with its single-page anchor',
  (section) => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'admin', role: 100 })
    const beforeLoad = (
      Route as unknown as {
        beforeLoad: (context: { params: { section: string } }) => void
      }
    ).beforeLoad
    expect(() => beforeLoad({ params: { section } })).toThrow(
      expect.objectContaining({
        to: '/dashboard/$section',
        params: { section: 'custom' },
        hash: section === 'flow' ? 'flow' : 'monitoring',
        replace: true,
      })
    )
    const options = vi.mocked(redirect).mock.calls[0][0] as {
      search: (previous: Record<string, unknown>) => Record<string, unknown>
    }
    const previous = {
      from: 'now-24h',
      to: 'now',
      'var-channels': ['2', '17'],
      editPanel: 'panel-1',
      tab: 'queries',
      viewPanel: 'panel-2',
    }
    expect(options.search(previous)).toEqual({
      from: 'now-24h',
      to: 'now',
      'var-channels': ['2', '17'],
    })
    expect(previous.editPanel).toBe('panel-1')
  }
)

it('shows only Overview and the single administrator dashboard in section navigation', () => {
  expect(
    getDashboardSectionNavItems(t, { isAdmin: true }).map((item) => item.url)
  ).toEqual(['/dashboard/overview', '/dashboard/custom'])
  expect(getDashboardSectionNavItems(t).map((item) => item.url)).toEqual([
    '/dashboard/overview',
  ])
  expect(DASHBOARD_SECTION_IDS).toEqual([
    'overview',
    'custom',
    'models',
    'flow',
    'users',
  ])
})

it('removes the management page when the current administrator becomes a member', () => {
  useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 100 })
  const Component = (Route as unknown as { component: () => ReactElement })
    .component
  render(<Component />)
  expect(screen.getByText('Native route')).toBeTruthy()
  act(() =>
    useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 1 })
  )
  expect(screen.queryByText('Native route')).toBeNull()
  expect(navigation.redirects).toContainEqual(
    expect.objectContaining({
      to: '/dashboard/$section',
      params: { section: 'overview' },
    })
  )
})
