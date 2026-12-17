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
import { Route as MarketplaceRoute } from '@/routes/_authenticated/mcp-marketplace'
import { useAuthStore } from '@/stores/auth-store'

import { MCPPage } from '..'

const clients: QueryClient[] = []
afterEach(() => {
  for (const client of clients.splice(0)) client.clear()
  useAuthStore.getState().auth.reset()
})

async function renderPage(
  tab: 'marketplace' | 'mine' | 'admin',
  callback = ''
) {
  const admin = tab === 'admin'
  if (admin) {
    useAuthStore.getState().auth.setUser({
      id: 1,
      username: 'admin',
      role: ROLE.ADMIN,
      permissions: { admin_permissions: { mcp: { sensitive_write: true } } },
    })
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  client.setQueryData(['status'], { mcp_enabled: true })
  clients.push(client)
  const root = createRootRoute()
  const route = createRoute({
    getParentRoute: () => root,
    path: admin ? '/mcp' : '/mcp-marketplace',
    component: () => <MCPPage admin={admin} />,
    validateSearch: MarketplaceRoute.options.validateSearch,
  })
  const router = createRouter({
    routeTree: root.addChildren([route]),
    history: createMemoryHistory({
      initialEntries: [
        admin ? '/mcp' : `/mcp-marketplace?tab=${tab}${callback}`,
      ],
    }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return router
}

const market = {
  id: 'market',
  name: 'Market tools',
  source: 'marketplace',
  enabled: true,
  type: 'streamable-http',
  status: 'disconnected',
  authorization_status: 'unauthorized',
  has_connection: false,
  gateway_url: 'https://gateway.example/mcp/market',
}

function success(data: unknown = {}) {
  return { data: { success: true, data } }
}

function catalog(items: unknown[], total = items.length, mine = total) {
  return success({ items, total, mine_total: mine })
}

const personal = {
  ...market,
  id: 'private',
  name: 'Custom tools',
  source: 'personal',
  status: 'paused',
  authorization_status: 'authorized',
  has_connection: true,
  url: 'https://example.com/mcp',
  revision: 'original',
}

test.each(['admin', 'marketplace', 'personal'] as const)(
  'removing the last %s server on page two confirms the revision and keeps pagination usable',
  async (scope) => {
    const admin = scope === 'admin'
    const user = userEvent.setup()
    const first = { ...market, has_connection: true }
    const last = {
      ...first,
      id: 'last',
      name: 'Last server',
      revision: 'original',
      source: scope === 'personal' ? scope : 'marketplace',
    }
    let removed = false
    const get = vi
      .spyOn(api, 'get')
      .mockImplementation(async (_url, config) => {
        const params = config?.params as { page?: number } | undefined
        const lastPage = removed ? [] : [last]
        return catalog(
          params?.page === 2 ? lastPage : [first],
          removed ? 50 : 51
        )
      })
    const request = vi.spyOn(api, 'request').mockImplementation(async () => {
      removed = true
      return success()
    })
    await renderPage(admin ? 'admin' : 'mine')
    await user.click(await screen.findByRole('button', { name: 'Next' }))
    await screen.findByText('Last server')
    const remove = screen.getByRole('button', {
      name: admin ? 'Delete' : 'Remove Last server',
    })
    await user.click(remove)
    const name = admin ? 'Delete MCP server' : 'Remove MCP server'
    const dialog = await screen.findByRole('alertdialog', { name })
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(request).not.toHaveBeenCalled()
    await user.click(remove)
    const confirmed = await screen.findByRole('alertdialog', { name })
    await user.click(
      within(confirmed).getByRole('button', { name: 'Continue' })
    )
    await screen.findByText(
      admin ? 'No MCP servers found' : 'No MCP servers added yet'
    )
    const resource = {
      admin: 'servers',
      personal: 'personal',
      marketplace: 'subscriptions',
    }[scope]
    expect(request).toHaveBeenCalledOnce()
    expect(request.mock.calls[0][0]).toMatchObject({
      method: 'DELETE',
      url: `/api/mcp/${resource}/last`,
      data: '{"revision":"original"}',
      headers: { 'X-MCP-Request': '1' },
    })
    expect(request.mock.calls[0][0]?.headers).not.toHaveProperty(
      'X-Security-Proof'
    )
    expect(get.mock.calls.some(([url]) => url === '/api/verify/methods')).toBe(
      false
    )
    const previous = screen.getByRole('button', { name: 'Previous' })
    expect(previous).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
    await user.click(previous)
    expect(await screen.findByText(market.name)).toBeInTheDocument()
  }
)

test.each([
  ['success', 'MCP authorization completed.'],
  ['failed', 'MCP authorization failed or expired. Please reconnect.'],
])(
  'OAuth callback %s loads the saved state without triggering a check',
  async (result, message) => {
    vi.spyOn(api, 'get').mockResolvedValue(catalog([market]))
    const request = vi.spyOn(api, 'request').mockResolvedValue(success())
    await renderPage('mine', `&oauth=${result}&server=ab12cd34`)
    expect(await screen.findByText(message)).toBeVisible()
    expect(await screen.findByRole('switch')).not.toBeChecked()
    expect(request).not.toHaveBeenCalled()
  }
)

test.each(['admin', 'mine', 'marketplace'] as const)(
  'the %s menu supports manual creation and JSON import',
  async (tab) => {
    const user = userEvent.setup()
    vi.spyOn(api, 'get').mockResolvedValue(catalog([]))
    const request = vi
      .spyOn(api, 'request')
      .mockImplementation(async ({ url }) =>
        success(url?.endsWith('/import') ? { ids: ['tools'] } : { id: 'tools' })
      )
    await renderPage(tab)
    const admin = tab === 'admin'
    const base = admin ? '/api/mcp/servers' : '/api/mcp/personal'
    const config = '{"mcpServers":{"Tools":{"url":"https://example.com/mcp"}}}'
    for (const json of [false, true]) {
      const add = await screen.findByRole('button', { name: 'Add MCP server' })
      await waitFor(() => expect(add).toBeEnabled())
      expect(
        screen.queryByRole('button', { name: 'Import JSON' })
      ).not.toBeInTheDocument()
      expect(add).toHaveAttribute('aria-expanded', 'false')
      add.focus()
      await user.keyboard('{Enter}')
      expect(add).toHaveAttribute('aria-expanded', 'true')
      const name = json
        ? 'Paste JSON configuration'
        : 'Manually enter configuration'
      await user.click(await screen.findByRole('menuitem', { name }))
      const dialog = within(
        await screen.findByRole('dialog', {
          name: json ? 'Import MCP configuration' : 'Add MCP server',
        })
      )
      if (tab === 'marketplace') {
        await user.keyboard('{Escape}')
      } else {
        if (json) {
          expect(dialog.getByRole('button', { name: 'Import' })).toBeDisabled()
          await user.click(
            dialog.getByRole('textbox', { name: 'MCP JSON configuration' })
          )
          await user.paste(config)
        } else {
          await user.click(dialog.getByRole('textbox', { name: 'Server name' }))
          await user.paste('Tools')
          await user.click(dialog.getByRole('textbox', { name: 'Server URL' }))
          await user.paste('https://example.com/mcp')
        }
        const save = admin ? 'Save' : 'Add'
        await user.click(
          dialog.getByRole('button', { name: json ? 'Import' : save })
        )
        await waitFor(() =>
          expect(request).toHaveBeenCalledTimes(admin ? 1 : 2)
        )
        const [create, connect] = request.mock.calls
        expect(create[0]).toMatchObject({
          method: 'POST',
          url: json ? `${base}/import` : base,
          headers: { 'X-MCP-Request': '1' },
        })
        if (json) expect(create[0].data).toBe(config)
        expect(create[0].headers).not.toHaveProperty('X-Security-Proof')
        if (!admin) expect(connect[0].url).toBe('/api/mcp/connections/tools')
        request.mockClear()
      }
      await waitFor(() =>
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      )
    }
  }
)

test('the market connection dot follows pause and resume', async () => {
  const user = userEvent.setup()
  let paused = false
  vi.spyOn(api, 'get').mockImplementation(async () => {
    const server = {
      ...market,
      has_connection: true,
      authorization_status: 'authorized',
      status: paused ? 'paused' : 'connected',
    }
    return catalog([server])
  })
  const request = vi
    .spyOn(api, 'request')
    .mockImplementation(async (config) => {
      if (config.url === '/api/mcp/connections/market') {
        paused = config.data === '{"enabled":false}'
      }
      return success()
    })
  await renderPage('mine')
  const row = await screen.findByRole('article', { name: market.name })
  const toggle = within(row).getByRole('switch')
  expect(toggle).toBeChecked()
  expect(within(row).getByRole('img', { name: 'Connected' })).toHaveClass(
    'bg-success'
  )
  expect(row).not.toHaveTextContent(/Authorized|Authorization required again/)
  expect(
    within(row).getByRole('button', { name: 'Remove Market tools' })
  ).toBeEnabled()
  expect(request).not.toHaveBeenCalled()

  await user.click(toggle)
  await waitFor(() => expect(toggle).not.toBeChecked())
  expect(within(row).getByRole('img', { name: 'Paused' })).toHaveClass(
    'bg-muted-foreground'
  )
  expect(row).not.toHaveTextContent(/Authorized|Not connected/)
  await waitFor(() =>
    expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
  )
  await user.click(toggle)
  await waitFor(() => expect(toggle).toBeChecked())
  await waitFor(() =>
    expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
  )
  expect(request).toHaveBeenCalledTimes(2)
  for (const [index, enabled] of [false, true].entries()) {
    expect(request).toHaveBeenNthCalledWith(
      index + 1,
      expect.objectContaining({
        method: 'PUT',
        url: '/api/mcp/connections/market',
        data: JSON.stringify({ enabled }),
      })
    )
  }
  expect(within(row).getByRole('img', { name: 'Connected' })).toHaveClass(
    'bg-success'
  )
})

test.each(['personal', 'marketplace'])(
  'the %s row offers only the removal icon and details allow deleting just the authorization',
  async (source) => {
    const user = userEvent.setup()
    let deleted = false
    vi.spyOn(api, 'get').mockImplementation(async () => {
      const server = {
        ...market,
        source,
        has_connection: true,
        status: deleted ? 'disconnected' : 'paused',
        authorization_status: deleted ? 'unauthorized' : 'authorized',
      }
      return catalog([server])
    })
    const request = vi
      .spyOn(api, 'request')
      .mockImplementation(async (config) => {
        if (config.method === 'DELETE') deleted = true
        return success()
      })
    await renderPage('mine')
    const row = within(
      await screen.findByRole('article', { name: market.name })
    )
    expect(
      row.getByRole('button', { name: 'Remove Market tools' })
    ).toHaveTextContent(/^$/)
    expect(
      row.queryByRole('button', { name: 'Delete authorization' })
    ).not.toBeInTheDocument()
    await user.click(row.getByRole('button', { name: market.name }))
    const details = within(
      await screen.findByRole('dialog', { name: market.name })
    )
    const remove = details.getByRole('button', { name: 'Delete authorization' })
    remove.focus()
    await user.keyboard('{Enter}')
    await user.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(request).not.toHaveBeenCalled()
    await user.click(remove)
    const dialog = within(
      await screen.findByRole('alertdialog', {
        name: 'Delete MCP authorization',
      })
    )
    await user.click(dialog.getByRole('button', { name: 'Delete' }))
    expect(await details.findByText('Not connected')).toBeVisible()
    expect(request).toHaveBeenCalledOnce()
    expect(request).toHaveBeenCalledWith(
      expect.objectContaining({
        method: 'DELETE',
        url: '/api/mcp/connections/market',
      })
    )
    expect(
      details.queryByRole('button', { name: 'Delete authorization' })
    ).not.toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
    expect(row.getByText('Not connected')).toBeVisible()
    await user.click(row.getByRole('switch'))
    await waitFor(() =>
      expect(request).toHaveBeenLastCalledWith(
        expect.objectContaining({
          method: 'POST',
          url: '/api/mcp/connections/market',
        })
      )
    )
  }
)

test.each([true, false])(
  'market installation uses one connect request and retains membership (discovery succeeds: %s)',
  async (succeeds) => {
    const user = userEvent.setup()
    let added = false
    const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
      const items =
        url === '/api/mcp/connections' && !added
          ? []
          : [
              {
                ...market,
                has_connection: added,
                status: added && succeeds ? 'connected' : 'disconnected',
              },
            ]
      return catalog(items, items.length, added ? 1 : 0)
    })
    const request = vi
      .spyOn(api, 'request')
      .mockImplementation(async (config) => {
        added = config.url === '/api/mcp/connections/market'
        if (succeeds) {
          return success()
        }
        return {
          data: {
            success: false,
            message:
              'MCP OAuth discovery is unavailable. Check the authentication mode.',
          },
        }
      })
    const router = await renderPage('marketplace')
    await user.click(
      await screen.findByRole('button', {
        name: 'Add Market tools to My MCP servers',
      })
    )
    await waitFor(() => expect(router.state.location.search.tab).toBe('mine'))
    const row = await screen.findByRole('article', { name: 'Market tools' })
    if (succeeds) {
      expect(within(row).getByRole('switch')).toBeChecked()
    } else {
      expect(within(row).getByRole('switch')).not.toBeChecked()
    }
    expect(row).not.toHaveTextContent('Not authorized')
    expect(
      screen.getByRole('tab', { name: 'My MCP servers 1' })
    ).toHaveAttribute('aria-selected', 'true')
    expect(request).toHaveBeenCalledOnce()
    expect(request).toHaveBeenCalledWith(
      expect.objectContaining({
        method: 'POST',
        url: '/api/mcp/connections/market',
      })
    )
    expect(get.mock.calls.map(([url]) => url)).toEqual([
      '/api/mcp/marketplace',
      '/api/mcp/connections',
    ])
    await user.click(screen.getByRole('tab', { name: 'Market' }))
    expect(
      await screen.findByRole('button', { name: 'Added to My MCP servers' })
    ).toBeDisabled()
  }
)

test('My MCP servers groups personal and market services and opens the personal configuration from its detail endpoint', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/mcp/personal/private') {
      return success({
        ...personal,
        url: 'https://example.com/fresh',
        timeout: 30,
        revision: 'new',
      })
    }
    return catalog([personal, { ...market, has_connection: true }])
  })
  await renderPage('mine')
  expect(
    await screen.findByRole('region', { name: 'Custom' })
  ).toHaveTextContent('Custom tools')
  expect(screen.getByRole('region', { name: 'Market' })).toHaveTextContent(
    'Market tools'
  )
  for (const name of ['Custom tools', 'Market tools']) {
    const list = screen.getByRole('article', { name }).parentElement
    expect(list).toHaveClass('flex', 'flex-col')
  }
  await user.click(screen.getByRole('button', { name: 'Edit Custom tools' }))
  expect(
    await screen.findByRole('textbox', { name: 'Server URL' })
  ).toHaveValue('https://example.com/fresh')
  expect(
    screen.getByRole('spinbutton', { name: 'Timeout (seconds)' })
  ).toHaveValue(30)
  expect(get.mock.calls.map(([url]) => url)).toContain(
    '/api/mcp/personal/private'
  )
})

test('canceling verification preserves edits and a verified rename leaves a paused server paused', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/verify/methods') {
      return success({
        scope: 'mcp.connect',
        methods: [{ method: 'password', available: true }],
        oauth_providers: [],
        password_encryption_enabled: false,
      })
    }
    return url === '/api/mcp/personal/private'
      ? success(personal)
      : catalog([personal])
  })
  const request = vi
    .spyOn(api, 'request')
    .mockResolvedValue(success({ id: 'private' }))
  vi.spyOn(api, 'post').mockResolvedValue(
    success({
      proof_token: 'edit-proof',
      method: 'password',
      scope: 'mcp.connect',
      expires_at: Math.floor(Date.now() / 1000) + 60,
    })
  )
  await renderPage('mine')
  await user.click(
    await screen.findByRole('button', { name: 'Edit Custom tools' })
  )
  const name = await screen.findByRole('textbox', { name: 'Server name' })
  await user.clear(name)
  await user.type(name, 'Unsaved tools')
  const reads = get.mock.calls.filter(([url]) =>
    String(url).startsWith('/api/mcp/')
  ).length
  await user.click(screen.getByRole('button', { name: 'Save' }))
  let verification = within(
    await screen.findByRole('dialog', { name: 'Security verification' })
  )
  await verification.findByLabelText('Password', { selector: 'input' })
  await user.click(verification.getByRole('button', { name: 'Cancel' }))
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
  )
  expect(screen.getByRole('textbox', { name: 'Server name' })).toHaveValue(
    'Unsaved tools'
  )
  expect(request).not.toHaveBeenCalled()
  expect(
    get.mock.calls.filter(([url]) => String(url).startsWith('/api/mcp/'))
  ).toHaveLength(reads)

  await user.click(screen.getByRole('button', { name: 'Save' }))
  verification = within(
    await screen.findByRole('dialog', { name: 'Security verification' })
  )
  await user.type(
    await verification.findByLabelText('Password', { selector: 'input' }),
    'test-password'
  )
  await user.click(verification.getByRole('button', { name: 'Verify' }))
  await waitFor(() =>
    expect(request).toHaveBeenCalledWith(
      expect.objectContaining({
        method: 'PUT',
        url: '/api/mcp/personal/private',
        headers: expect.objectContaining({ 'X-Security-Proof': 'edit-proof' }),
      })
    )
  )
  expect(JSON.parse(request.mock.calls[0][0].data as string)).toMatchObject({
    name: 'Unsaved tools',
    revision: 'original',
  })
  await waitFor(() =>
    expect(
      screen.queryByRole('dialog', { name: 'Edit MCP server' })
    ).not.toBeInTheDocument()
  )
  const toggle = await screen.findByRole('switch')
  await waitFor(() =>
    expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
  )
  expect(toggle).not.toBeChecked()
  expect(request.mock.calls.map(([config]) => config.url)).toEqual([
    '/api/mcp/personal/private',
  ])
})

test('embedded marketplace hides personal data until the host identity is verified', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue(catalog([market]))
  await renderPage('mine', '&embed=true')
  expect(
    await screen.findByText(
      'MCP authorization expired or could not be verified.'
    )
  ).toBeInTheDocument()
  expect(screen.queryByText(market.name)).not.toBeInTheDocument()
  expect(get.mock.calls.some(([url]) => url === '/api/mcp/connections')).toBe(
    false
  )
})

test('turning on a saved server does not run a health check', async () => {
  const user = userEvent.setup()
  const server = { ...market, has_connection: true }
  vi.spyOn(api, 'get').mockResolvedValue(catalog([server]))
  const request = vi.spyOn(api, 'request').mockImplementation(async () => {
    server.status = 'connected'
    return success()
  })
  await renderPage('mine')
  await user.click(await screen.findByRole('switch'))
  await waitFor(() => expect(screen.getByRole('switch')).toBeChecked())
  expect(screen.getByText('Connected')).toBeVisible()
  expect(request).toHaveBeenCalledTimes(1)
})

test('an invalid grant opens details for explicit deletion without starting OAuth', async () => {
  const user = userEvent.setup()
  const server = {
    ...market,
    has_connection: true,
    status: 'reauthorize',
    authorization_status: 'reauthorize',
  }
  vi.spyOn(api, 'get').mockResolvedValue(catalog([server]))
  const request = vi.spyOn(api, 'request')
  await renderPage('mine')
  await user.click(await screen.findByRole('switch'))
  const dialog = within(await screen.findByRole('dialog'))
  expect(
    dialog.getByRole('button', { name: 'Delete authorization' })
  ).toBeEnabled()
  expect(request).not.toHaveBeenCalled()
})
