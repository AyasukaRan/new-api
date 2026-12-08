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
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { OperationsPanel } from '../components/operations-panel'
import type { OperationRun, OperationTarget } from '../operations-api'

const target: OperationTarget = {
  target_id: 'home-web',
  node_name: 'ran-110',
  component: 'web',
  lane: 'public',
  current_version: 'v1',
  active_instance: 'v1:digest',
  last_seen_at: 1730650000,
  runtime_state: null,
  active_requests: null,
  capabilities: ['publish', 'rollback'],
  blocked_reason: null,
}
const run: OperationRun = {
  run_id: 'abc123',
  target_id: target.target_id,
  node_name: target.node_name,
  component: 'web',
  lane: 'public',
  release_id: 'next',
  from_version: 'v1',
  to_version: 'v2',
  direction: 'apply',
  status: 'ready',
  phase: 'preflight',
  revision: 3,
  actor_id: 1,
  created_at: 1730650000,
  updated_at: 1730650000,
  gate_checks: [
    { name: 'Release preflight', passed: true, code: 'preflight_passed' },
  ],
  pending_requests: null,
  pending_connections: null,
  last_error_code: null,
  allowed_actions: ['apply', 'pause'],
  events: [
    { action: 'create', actor_id: 1, at: 1730650000, phase: 'preflight' },
  ],
}
let client: QueryClient
let enabled: boolean
let currentTarget: OperationTarget
let currentRun: OperationRun
let runs: OperationRun[]
let method: 'session' | 'password'
let failAction: boolean

beforeEach(() => {
  vi.stubGlobal('crypto', {
    getRandomValues: globalThis.crypto.getRandomValues.bind(globalThis.crypto),
  })
  enabled = true
  currentTarget = structuredClone(target)
  currentRun = structuredClone(run)
  runs = []
  method = 'session'
  failAction = false
  client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/operations/targets') {
      return {
        data: { success: true, enabled, data: enabled ? [currentTarget] : [] },
      }
    }
    if (url === '/api/operations/releases') {
      return {
        data: {
          success: true,
          data: [
            {
              release_id: 'next',
              version: 'v2',
              artifact_digest: 'digest',
              compatible: true,
              blocked_reason: null,
            },
          ],
        },
      }
    }
    if (url === '/api/operations/runs') {
      return { data: { success: true, data: runs } }
    }
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope: 'operations.release',
            methods: [{ method, available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
  vi.spyOn(api, 'post').mockImplementation(async (url, body) => {
    if (url === '/api/operations/runs') {
      runs = [currentRun]
      return { data: { success: true, data: currentRun } }
    }
    if (url === '/api/verify') {
      return {
        data: {
          success: true,
          data: {
            scope: 'operations.release',
            method,
            proof_token: 'one-use-proof',
            expires_at: Math.floor(Date.now() / 1000) + 60,
          },
        },
      }
    }
    if (url === '/api/operations/runs/abc123/actions') {
      if (failAction) {
        return {
          data: {
            success: false,
            message: 'Operations run changed. Refresh and try again.',
          },
        }
      }
      currentRun = {
        ...currentRun,
        status: 'running',
        phase: 'checking',
        revision: 4,
        allowed_actions: ['pause'],
      }
      runs = [currentRun]
      return { data: { success: true, data: currentRun } }
    }
    throw new Error(`Unexpected POST ${url} ${String(body)}`)
  })
})

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.getState().auth.setUser(null)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderPanel() {
  render(
    <QueryClientProvider client={client}>
      <OperationsPanel />
    </QueryClientProvider>
  )
}

test('an unconnected executor never offers preflight or reports an empty success', async () => {
  enabled = false
  renderPanel()
  expect(
    await screen.findByText('Operations executor is not connected.')
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Run preflight' })
  ).not.toBeInTheDocument()
  expect(api.post).not.toHaveBeenCalled()
  expect(api.get).not.toHaveBeenCalledWith(
    '/api/operations/runs',
    expect.anything()
  )
})

test('observe targets remain read-only and unknown pending counts remain unreported', async () => {
  currentTarget.capabilities = []
  currentTarget.blocked_reason =
    'Release execution is not available for this target.'
  runs = [currentRun]
  renderPanel()
  expect(
    await screen.findByText(
      'Release execution is not available for this target.'
    )
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Run preflight' })
  ).not.toBeInTheDocument()
  expect(
    await screen.findByRole('button', { name: 'Publish release' })
  ).toBeDisabled()
  expect(screen.getByText('Pending requests').parentElement).toHaveTextContent(
    'Not reported'
  )
  expect(
    screen.getByText('Pending connections').parentElement
  ).toHaveTextContent('Not reported')
})

test('preflight binds the observed instance and publication uses one proof bound to the confirmed revision', async () => {
  renderPanel()
  await screen.findByRole('option', { name: 'v2' })
  await userEvent.selectOptions(
    screen.getByLabelText('Release version'),
    'next'
  )
  await userEvent.click(screen.getByRole('button', { name: 'Run preflight' }))
  await screen.findByRole('button', { name: 'Publish release' })
  expect(api.post).toHaveBeenCalledWith(
    '/api/operations/runs',
    expect.objectContaining({
      target_id: 'home-web',
      release_id: 'next',
      expected_instance: 'v1:digest',
      request_id: expect.any(String),
    }),
    expect.objectContaining({
      headers: {
        'X-Operations-Request': '1',
        'Content-Type': 'application/json',
      },
      singleUseAuthorization: true,
    })
  )
  await userEvent.click(screen.getByRole('button', { name: 'Publish release' }))
  const confirmation = screen.getByRole('alertdialog')
  expect(confirmation).toHaveTextContent('v1 → v2')
  await userEvent.click(
    within(confirmation).getByRole('button', { name: 'Publish release' })
  )
  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith(
      '/api/operations/runs/abc123/actions',
      expect.objectContaining({ action: 'apply', expected_revision: 3 }),
      expect.objectContaining({
        headers: {
          'X-Operations-Request': '1',
          'Content-Type': 'application/json',
          'X-Security-Proof': 'one-use-proof',
        },
        singleUseAuthorization: true,
      })
    )
  )
  const verification = vi
    .mocked(api.post)
    .mock.calls.find(([url]) => url === '/api/verify')
  const submission = vi
    .mocked(api.post)
    .mock.calls.find(([url]) => url === '/api/operations/runs/abc123/actions')
  expect(verification?.[1]).toMatchObject({
    scope: 'operations.release',
    context: {
      ...(submission?.[1] as Record<string, unknown>),
      run_id: 'abc123',
    },
  })
  expect(await screen.findByText('Running')).toBeInTheDocument()
  expect(submission?.[1]).toMatchObject({
    request_id: expect.stringMatching(/^ops-[A-Za-z0-9_-]+$/),
  })
  expect(
    screen.queryByRole('button', { name: 'Roll back release' })
  ).not.toBeInTheDocument()
})

test('cancelling verification leaves the release unchanged and sends no action', async () => {
  method = 'password'
  runs = [currentRun]
  renderPanel()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Publish release' })
  )
  await userEvent.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Publish release',
    })
  )
  const dialog = await screen.findByRole('dialog', { name: 'Publish release' })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  expect(
    vi
      .mocked(api.post)
      .mock.calls.filter(([url]) => String(url).endsWith('/actions'))
  ).toHaveLength(0)
})

test('a rejected revision is shown without retrying the one-use action', async () => {
  failAction = true
  runs = [currentRun]
  renderPanel()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Publish release' })
  )
  await userEvent.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Publish release',
    })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Operations run changed. Refresh and try again.'
  )
  expect(
    vi
      .mocked(api.post)
      .mock.calls.filter(([url]) => String(url).endsWith('/actions'))
  ).toHaveLength(1)
})

test('rollback confirmation shows the actual reverse version direction', async () => {
  currentRun = {
    ...currentRun,
    status: 'completed',
    allowed_actions: ['rollback'],
  }
  runs = [currentRun]
  renderPanel()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Roll back release' })
  )
  expect(screen.getByRole('alertdialog')).toHaveTextContent('v2 → v1')
  expect(api.post).not.toHaveBeenCalled()
})
