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
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { MCPPage } from '..'

const server = {
  id: 'server',
  name: 'Tools',
  revision: 'original',
  url: 'https://example.com/mcp',
  gateway_url: 'https://gateway.example/mcp/server',
  type: 'streamable-http',
  enabled: true,
}

const clients: QueryClient[] = []
afterEach(() => {
  for (const client of clients.splice(0)) client.clear()
  useAuthStore.getState().auth.reset()
})

async function renderManagement(
  items: (typeof server)[],
  total = items.length
) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items, total } },
  })
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: ROLE.ADMIN,
    permissions: { admin_permissions: { mcp: { sensitive_write: true } } },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  client.setQueryData(['status'], { mcp_enabled: true })
  clients.push(client)
  const root = createRootRoute()
  const route = createRoute({
    getParentRoute: () => root,
    path: '/mcp',
    component: () => <MCPPage admin />,
  })
  const router = createRouter({
    routeTree: root.addChildren([route]),
    history: createMemoryHistory({ initialEntries: ['/mcp'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

test('saving a new shared server submits directly from the form', async () => {
  const user = userEvent.setup()
  const request = vi.spyOn(api, 'request').mockResolvedValue({
    data: { success: true, data: { id: 'server' } },
  })
  await renderManagement([])
  await user.click(
    await screen.findByRole('button', { name: 'Add MCP server' })
  )
  await user.click(
    await screen.findByRole('menuitem', {
      name: 'Manually enter configuration',
    })
  )
  const dialog = within(
    await screen.findByRole('dialog', { name: 'Add MCP server' })
  )
  await user.click(dialog.getByRole('textbox', { name: 'Server name' }))
  await user.paste(server.name)
  await user.click(dialog.getByRole('textbox', { name: 'Server URL' }))
  await user.paste(server.url)
  await user.click(dialog.getByRole('button', { name: 'Save' }))

  await waitFor(() => expect(request).toHaveBeenCalledOnce())
  expect(request.mock.calls[0][0]).toMatchObject({
    method: 'POST',
    url: '/api/mcp/servers',
    headers: { 'X-MCP-Request': '1' },
  })
  expect(request.mock.calls[0][0]?.headers).not.toHaveProperty(
    'X-Security-Proof'
  )
})

test('confirming deletion submits directly from the confirmation dialog', async () => {
  const user = userEvent.setup()
  const request = vi.spyOn(api, 'request').mockResolvedValue({
    data: { success: true, data: {} },
  })
  await renderManagement([server])
  await user.click(await screen.findByRole('button', { name: 'Delete' }))
  const dialog = within(
    await screen.findByRole('alertdialog', { name: 'Delete MCP server' })
  )
  expect(request).not.toHaveBeenCalled()
  await user.click(dialog.getByRole('button', { name: 'Continue' }))

  await waitFor(() => expect(request).toHaveBeenCalledOnce())
  expect(request.mock.calls[0][0]).toMatchObject({
    method: 'DELETE',
    url: '/api/mcp/servers/server',
    data: '{"revision":"original"}',
    headers: { 'X-MCP-Request': '1' },
  })
  expect(request.mock.calls[0][0]?.headers).not.toHaveProperty(
    'X-Security-Proof'
  )
})

test('the single add entry imports JSON and closes after a successful submission', async () => {
  const user = userEvent.setup()
  const request = vi.spyOn(api, 'request').mockResolvedValue({
    data: { success: true, data: { ids: ['server'] } },
  })
  await renderManagement([])
  const add = await screen.findByRole('button', { name: 'Add MCP server' })
  expect(
    screen.queryByRole('button', { name: 'Import JSON' })
  ).not.toBeInTheDocument()
  expect(add).toHaveAttribute('aria-expanded', 'false')
  add.focus()
  await user.keyboard('{Enter}')
  expect(add).toHaveAttribute('aria-expanded', 'true')
  await user.click(
    await screen.findByRole('menuitem', { name: 'Paste JSON configuration' })
  )
  const dialog = within(
    await screen.findByRole('dialog', { name: 'Import MCP configuration' })
  )
  expect(dialog.getByRole('button', { name: 'Import' })).toBeDisabled()
  const configuration = JSON.stringify({
    mcpServers: { Tools: { url: server.url } },
  })
  await user.click(
    dialog.getByRole('textbox', { name: 'MCP JSON configuration' })
  )
  await user.paste(configuration)
  await user.click(dialog.getByRole('button', { name: 'Import' }))
  await waitFor(() => expect(request).toHaveBeenCalledOnce())
  expect(request.mock.calls[0][0]).toMatchObject({
    method: 'POST',
    url: '/api/mcp/servers/import',
    data: configuration,
  })
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
})

test('deleting the last server on page two keeps navigation back to the remaining servers', async () => {
  const user = userEvent.setup()
  let removed = false
  await renderManagement([server], 51)
  vi.mocked(api.get).mockImplementation(async (_url, config) => {
    const params = config?.params as { page?: number } | undefined
    let items = [server]
    if (params?.page === 2) {
      items = removed ? [] : [{ ...server, id: 'last', name: 'Last server' }]
    }
    return {
      data: { success: true, data: { items, total: removed ? 50 : 51 } },
    }
  })
  vi.spyOn(api, 'request').mockImplementation(async () => {
    removed = true
    return { data: { success: true, data: {} } }
  })
  await user.click(await screen.findByRole('button', { name: 'Next' }))
  await screen.findByText('Last server')
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  const dialog = within(
    await screen.findByRole('alertdialog', { name: 'Delete MCP server' })
  )
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  await screen.findByText('No MCP servers found')
  const previous = screen.getByRole('button', { name: 'Previous' })
  expect(previous).toBeEnabled()
  expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
  await user.click(previous)
  expect(await screen.findByText('Tools')).toBeInTheDocument()
})
