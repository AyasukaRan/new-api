import { act, cleanup, render, screen } from '@testing-library/react'
import type { ReactElement } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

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
  redirect: (value: unknown) => value,
  Navigate: (props: unknown) => {
    navigation.redirects.push(props)
    return null
  },
}))

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
  navigation.redirects = []
})

it('redirects a member before loading the native dashboard route', () => {
  useAuthStore.getState().auth.setUser({ id: 1, username: 'member', role: 1 })
  const beforeLoad = (
    Route as unknown as {
      beforeLoad: (context: { params: { section: string } }) => void
    }
  ).beforeLoad
  expect(() => beforeLoad({ params: { section: 'custom' } })).toThrow(
    expect.objectContaining({
      to: '/dashboard/$section',
      params: { section: 'overview' },
    })
  )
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
