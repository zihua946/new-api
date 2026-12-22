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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { act, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, expect, test, vi } from 'vitest'

import { AuthenticatedLayout } from '@/components/layout/components/authenticated-layout'

import { PopupResult } from '../embed'

afterEach(() => {
  vi.useRealTimers()
  sessionStorage.removeItem('mcp:popup')
})

test.each([
  [false, 'MCP authorization completed.'],
  [true, 'MCP authorization failed or expired. Please reconnect.'],
] as const)(
  'a marked popup shows its result (failed=%s) for two seconds and closes once',
  (failed, message) => {
    vi.useFakeTimers()
    sessionStorage.setItem('mcp:popup', '1')
    const close = vi.spyOn(window, 'close').mockImplementation(() => {})
    render(
      <StrictMode>
        <PopupResult failed={failed} />
      </StrictMode>
    )

    expect(screen.getByRole('heading', { name: message })).toBeVisible()
    const progress = screen.getByRole('progressbar', {
      name: 'Closing this tab automatically',
    })
    expect(progress).toHaveAttribute('aria-valuenow', '0')
    act(() => vi.advanceTimersByTime(1000))
    expect(progress).toHaveAttribute('aria-valuenow', '50')
    act(() => vi.advanceTimersByTime(999))
    expect(close).not.toHaveBeenCalled()
    act(() => vi.advanceTimersByTime(1))
    expect(close).toHaveBeenCalledTimes(1)
    expect(screen.getByText('You can close this tab.')).toBeVisible()
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
    expect(sessionStorage.getItem('mcp:popup')).toBeNull()
    act(() => vi.advanceTimersByTime(2000))
    expect(close).toHaveBeenCalledTimes(1)
  }
)

test.each([null, '0'])(
  'a manual visit with marker %s never closes',
  (marker) => {
    vi.useFakeTimers()
    if (marker) sessionStorage.setItem('mcp:popup', marker)
    const close = vi.spyOn(window, 'close').mockImplementation(() => {})
    render(<PopupResult failed={false} />)
    expect(screen.getByText('You can close this tab.')).toBeVisible()
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
    act(() => vi.advanceTimersByTime(2000))
    expect(close).not.toHaveBeenCalled()
  }
)

test('leaving the result cancels the timer and consumes the marker', () => {
  vi.useFakeTimers()
  sessionStorage.setItem('mcp:popup', '1')
  const close = vi.spyOn(window, 'close').mockImplementation(() => {})
  const { unmount } = render(<PopupResult failed={false} />)
  unmount()
  render(<PopupResult failed={false} />)
  act(() => vi.advanceTimersByTime(2000))
  expect(close).not.toHaveBeenCalled()
})

test.each(['popup=success', 'popup=failed', 'authorize=true'])(
  'the MCP tab with %s displays the isolated authorization view',
  async (search) => {
    const root = createRootRoute({ component: AuthenticatedLayout })
    const route = createRoute({
      getParentRoute: () => root,
      path: '/mcp-marketplace',
      component: () => <PopupResult failed={search === 'popup=failed'} />,
    })
    const router = createRouter({
      routeTree: root.addChildren([route]),
      history: createMemoryHistory({
        initialEntries: [`/mcp-marketplace?${search}`],
      }),
    })
    await router.load()
    render(<RouterProvider router={router} />)
    expect(screen.getByRole('main')).toHaveClass('min-h-svh')
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
  }
)
