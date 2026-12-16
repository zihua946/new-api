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
import { Route as MarketplaceRoute } from '@/routes/_authenticated/mcp-marketplace'

import { MarketplacePage } from '../marketplace-page'

const clients: QueryClient[] = []
afterEach(() => {
  for (const client of clients.splice(0)) client.clear()
})

async function renderMarketplace(tab: 'marketplace' | 'mine', callback = '') {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  client.setQueryData(['status'], { mcp_enabled: true })
  clients.push(client)
  const root = createRootRoute()
  const route = createRoute({
    getParentRoute: () => root,
    path: '/mcp-marketplace',
    component: MarketplacePage,
    validateSearch: MarketplaceRoute.options.validateSearch,
  })
  const router = createRouter({
    routeTree: root.addChildren([route]),
    history: createMemoryHistory({
      initialEntries: [`/mcp-marketplace?tab=${tab}${callback}`],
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

test('removing the last subscription on page two keeps navigation back to the remaining servers', async () => {
  const user = userEvent.setup()
  let removed = false
  vi.spyOn(api, 'get').mockImplementation(async (_url, config) => {
    const params = config?.params as { page?: number } | undefined
    let items = [{ ...market, has_connection: true }]
    if (params?.page === 2) {
      items = removed
        ? []
        : [{ ...market, id: 'last', name: 'Last server', has_connection: true }]
    }
    const total = removed ? 50 : 51
    return {
      data: { success: true, data: { items, total, mine_total: total } },
    }
  })
  vi.spyOn(api, 'request').mockImplementation(async () => {
    removed = true
    return { data: { success: true, data: {} } }
  })
  await renderMarketplace('mine')
  await user.click(await screen.findByRole('button', { name: 'Next' }))
  await user.click(
    await screen.findByRole('button', { name: 'Remove Last server' })
  )
  const dialog = within(
    await screen.findByRole('alertdialog', { name: 'Remove MCP server' })
  )
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  await screen.findByText('No MCP servers added yet')
  const previous = screen.getByRole('button', { name: 'Previous' })
  expect(previous).toBeEnabled()
  expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
  await user.click(previous)
  expect(
    await screen.findByRole('article', { name: 'Market tools' })
  ).toBeInTheDocument()
})

test.each([
  ['success', 'MCP authorization completed.'],
  ['failed', 'MCP authorization failed or expired. Please reconnect.'],
])(
  'OAuth callback %s loads the saved state without triggering a check',
  async (result, message) => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: { items: [market], total: 1, mine_total: 1 },
      },
    })
    const request = vi.spyOn(api, 'request').mockResolvedValue({
      data: { success: true, data: {} },
    })
    await renderMarketplace('mine', `&oauth=${result}&server=ab12cd34`)
    expect(await screen.findByText(message)).toBeVisible()
    expect(await screen.findByRole('switch')).not.toBeChecked()
    expect(request).not.toHaveBeenCalled()
  }
)

test('an old check failure cannot override an enabled connection', async () => {
  const server = {
    ...market,
    status: 'connected',
    authorization_status: 'authorized',
    has_connection: true,
    check_status: 'error',
    check_error: 'authorization',
  }
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [server], total: 1, mine_total: 1 } },
  })
  const request = vi.spyOn(api, 'request')
  await renderMarketplace('mine')
  const row = within(await screen.findByRole('article', { name: market.name }))
  expect(row.getByRole('switch')).toBeChecked()
  expect(row.getByText('Connected')).toBeVisible()
  expect(row.queryByText('Check failed')).not.toBeInTheDocument()
  expect(
    row.queryByText('Authorization required again')
  ).not.toBeInTheDocument()
  expect(row.getByRole('button', { name: 'Remove Market tools' })).toBeEnabled()
  expect(
    row.queryByRole('button', { name: 'Delete authorization' })
  ).not.toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(request).not.toHaveBeenCalled()
})

test.each([
  ['marketplace', 'Manually enter configuration', 'Add MCP server'],
  ['marketplace', 'Paste JSON configuration', 'Import MCP configuration'],
  ['mine', 'Manually enter configuration', 'Add MCP server'],
  ['mine', 'Paste JSON configuration', 'Import MCP configuration'],
] as const)(
  'on the %s tab, %s opens the %s dialog',
  async (tab, action, dialog) => {
    const user = userEvent.setup()
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { items: [], total: 0, mine_total: 0 } },
    })
    await renderMarketplace(tab)

    const addButton = await screen.findByRole('button', {
      name: 'Add MCP server',
    })
    expect(addButton).toHaveAttribute('aria-expanded', 'false')
    addButton.focus()
    await user.keyboard('{Enter}')
    expect(addButton).toHaveAttribute('aria-expanded', 'true')
    await user.click(await screen.findByRole('menuitem', { name: action }))

    expect(await screen.findByRole('dialog', { name: dialog })).toBeVisible()
  }
)

test('the market connection dot follows the switch even when a paused grant and the last check disagree', async () => {
  const user = userEvent.setup()
  let paused = false
  vi.spyOn(api, 'get').mockImplementation(async () => {
    const server = {
      ...market,
      has_connection: true,
      authorization_status: 'authorized',
      status: paused ? 'paused' : 'connected',
      check_status: 'ok',
    }
    return {
      data: {
        success: true,
        data: { items: [server], total: 1, mine_total: 1 },
      },
    }
  })
  const request = vi
    .spyOn(api, 'request')
    .mockImplementation(async (config) => {
      if (config.url === '/api/mcp/connections/market') {
        paused = config.data === '{"enabled":false}'
      }
      return { data: { success: true, data: null } }
    })
  await renderMarketplace('mine')
  const row = await screen.findByRole('article', { name: market.name })
  const toggle = within(row).getByRole('switch')
  expect(toggle).toBeChecked()
  expect(within(row).getByRole('img', { name: 'Connected' })).toHaveClass(
    'bg-success'
  )
  expect(row).not.toHaveTextContent('Authorized')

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
      return {
        data: {
          success: true,
          data: { items: [server], total: 1, mine_total: 1 },
        },
      }
    })
    const request = vi
      .spyOn(api, 'request')
      .mockImplementation(async (config) => {
        if (config.method === 'DELETE') deleted = true
        return { data: { success: true, data: {} } }
      })
    await renderMarketplace('mine')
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
      return {
        data: {
          success: true,
          data: { items, total: items.length, mine_total: added ? 1 : 0 },
        },
      }
    })
    const request = vi
      .spyOn(api, 'request')
      .mockImplementation(async (config) => {
        added = config.url === '/api/mcp/connections/market'
        if (succeeds) {
          return { data: { success: true, data: {} } }
        }
        return {
          data: {
            success: false,
            message:
              'MCP OAuth discovery is unavailable. Check the authentication mode.',
          },
        }
      })
    const router = await renderMarketplace('marketplace')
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
  const personal = {
    ...market,
    id: 'private',
    name: 'Custom tools',
    source: 'personal',
    has_connection: true,
    url: 'https://example.com/original',
    revision: 'old',
  }
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/mcp/personal/private') {
      return {
        data: {
          success: true,
          data: {
            ...personal,
            url: 'https://example.com/fresh',
            timeout: 30,
            revision: 'new',
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: {
          items: [personal, { ...market, has_connection: true }],
          total: 2,
          mine_total: 2,
        },
      },
    }
  })
  await renderMarketplace('mine')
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
  expect(get).toHaveBeenCalledWith('/api/mcp/personal/private')
})

test.each(['manual', 'json'] as const)(
  'creating a personal server via %s submits without security verification',
  async (mode) => {
    const user = userEvent.setup()
    const get = vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { items: [], total: 0, mine_total: 0 } },
    })
    const saved =
      mode === 'manual' ? { id: 'personal' } : { count: 1, ids: ['personal'] }
    const request = vi
      .spyOn(api, 'request')
      .mockResolvedValueOnce({ data: { success: true, data: saved } })
      .mockResolvedValue({ data: { success: true, data: {} } })
    await renderMarketplace('mine')
    await user.click(
      await screen.findByRole('button', { name: 'Add MCP server' })
    )
    await user.click(
      await screen.findByRole('menuitem', {
        name:
          mode === 'manual'
            ? 'Manually enter configuration'
            : 'Paste JSON configuration',
      })
    )
    if (mode === 'manual') {
      await user.click(
        await screen.findByRole('textbox', { name: 'Server name' })
      )
      await user.paste('Personal')
      await user.click(screen.getByRole('textbox', { name: 'Server URL' }))
      await user.paste('https://example.com/mcp')
      await user.click(screen.getByRole('button', { name: 'Add' }))
    } else {
      await user.click(
        await screen.findByRole('textbox', { name: 'MCP JSON configuration' })
      )
      await user.paste(
        '{"mcpServers":{"Personal":{"url":"https://example.com/mcp"}}}'
      )
      await user.click(screen.getByRole('button', { name: 'Import' }))
    }
    await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
    expect(request.mock.calls.map(([config]) => config.url)).toEqual([
      mode === 'manual' ? '/api/mcp/personal' : '/api/mcp/personal/import',
      '/api/mcp/connections/personal',
    ])
    const config = request.mock.calls[0][0]
    expect(config).toMatchObject({
      method: 'POST',
      url: mode === 'manual' ? '/api/mcp/personal' : '/api/mcp/personal/import',
    })
    expect(config.headers).not.toHaveProperty('X-Security-Proof')
    expect(
      screen.queryByRole('dialog', { name: 'Security verification' })
    ).not.toBeInTheDocument()
  }
)

test.each(['personal', 'marketplace'] as const)(
  'removing a %s server submits after confirmation without security verification',
  async (source) => {
    const user = userEvent.setup()
    let removed = false
    const get = vi.spyOn(api, 'get').mockImplementation(async () => ({
      data: {
        success: true,
        data: {
          items: removed
            ? []
            : [
                {
                  ...market,
                  source,
                  has_connection: true,
                  revision: 'original',
                },
              ],
          total: removed ? 0 : 1,
          mine_total: removed ? 0 : 1,
        },
      },
    }))
    const request = vi.spyOn(api, 'request').mockImplementation(async () => {
      removed = true
      return { data: { success: true, data: {} } }
    })
    await renderMarketplace('mine')
    await user.click(
      await screen.findByRole('button', { name: 'Remove Market tools' })
    )
    let dialog = within(
      await screen.findByRole('alertdialog', { name: 'Remove MCP server' })
    )
    await user.click(dialog.getByRole('button', { name: 'Cancel' }))
    expect(request).not.toHaveBeenCalled()
    await user.click(
      screen.getByRole('button', { name: 'Remove Market tools' })
    )
    dialog = within(
      await screen.findByRole('alertdialog', { name: 'Remove MCP server' })
    )
    await user.click(dialog.getByRole('button', { name: 'Continue' }))
    await waitFor(() => expect(request).toHaveBeenCalledOnce())
    expect(request.mock.calls[0][0]).toMatchObject({
      method: 'DELETE',
      url: `/api/mcp/${source === 'personal' ? 'personal' : 'subscriptions'}/market`,
      data: '{"revision":"original"}',
      headers: { 'X-MCP-Request': '1' },
    })
    expect(request.mock.calls[0][0]?.headers).not.toHaveProperty(
      'X-Security-Proof'
    )
    expect(get.mock.calls.some(([url]) => url === '/api/verify/methods')).toBe(
      false
    )
    await waitFor(() =>
      expect(
        screen.queryByRole('article', { name: 'Market tools' })
      ).not.toBeInTheDocument()
    )
    expect(
      screen.queryByRole('dialog', { name: 'Security verification' })
    ).not.toBeInTheDocument()
  }
)

test('canceling verification preserves edits and a verified rename leaves a paused server paused', async () => {
  const user = userEvent.setup()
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
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope: 'mcp.connect',
            methods: [{ method: 'password', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    if (url === '/api/mcp/personal/private') {
      return { data: { success: true, data: personal } }
    }
    return {
      data: {
        success: true,
        data: { items: [personal], total: 1, mine_total: 1 },
      },
    }
  })
  const request = vi.spyOn(api, 'request').mockResolvedValue({
    data: { success: true, data: { id: 'private' } },
  })
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        proof_token: 'edit-proof',
        method: 'password',
        scope: 'mcp.connect',
        expires_at: Math.floor(Date.now() / 1000) + 60,
      },
    },
  })
  await renderMarketplace('mine')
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

const consentTicket = 'a'.repeat(43)
const preview = {
  success: true,
  data: {
    app_id: 'partner',
    name: 'Library',
    origin: 'https://partner.example',
    host: 'library.example',
  },
}

test.each([
  ['Authorize', 'confirm'],
  ['Cancel', 'cancel'],
])(
  'partner consent previews before %s and submits the decision only once',
  async (button, action) => {
    const user = userEvent.setup()
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValueOnce({ data: preview })
      .mockImplementationOnce(() => new Promise(() => {}))
    await renderMarketplace('marketplace', `&mcp_request=${consentTicket}`)
    const dialog = within(
      await screen.findByRole('alertdialog', {
        name: 'Authorize MCP connection',
      })
    )
    expect(dialog.getByText(/partner wants to connect Library/)).toBeVisible()
    expect(dialog.getByText('library.example')).toBeVisible()
    expect(dialog.getByText(/https:\/\/partner.example/)).toBeVisible()
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith(
      '/api/mcp/integration/consent',
      { ticket: consentTicket, action: 'preview' },
      expect.objectContaining({ singleUseAuthorization: true })
    )
    const submit = dialog.getByRole('button', { name: button })
    submit.focus()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(submit).toBeDisabled())
    expect(post).toHaveBeenLastCalledWith(
      '/api/mcp/integration/consent',
      { ticket: consentTicket, action },
      expect.objectContaining({
        headers: { 'X-MCP-Request': '1' },
        singleUseAuthorization: true,
      })
    )
    expect(post).toHaveBeenCalledTimes(2)
  }
)

test('expired partner tickets offer no authorization action', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: false,
      message: 'MCP authorization expired or could not be verified.',
    },
  })
  await renderMarketplace('marketplace', `&mcp_request=${consentTicket}`)
  expect(
    await screen.findByText(
      'MCP authorization expired or could not be verified.'
    )
  ).toBeVisible()
  expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  expect(post).toHaveBeenCalledTimes(1)
})

test('a return address outside the previewed origin cannot be used after confirmation', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'post')
    .mockResolvedValueOnce({ data: preview })
    .mockResolvedValueOnce({
      data: {
        success: true,
        data: { return_url: 'https://another.example/done' },
      },
    })
  await renderMarketplace('marketplace', `&mcp_request=${consentTicket}`)
  await user.click(await screen.findByRole('button', { name: 'Authorize' }))
  expect(
    await screen.findByText(
      'MCP authorization expired or could not be verified.'
    )
  ).toBeVisible()
})

test('turning on a saved server does not run a health check', async () => {
  const user = userEvent.setup()
  const server = { ...market, has_connection: true }
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [server], total: 1, mine_total: 1 } },
  })
  const request = vi.spyOn(api, 'request').mockImplementation(async () => {
    server.status = 'connected'
    return { data: { success: true, data: {} } }
  })
  await renderMarketplace('mine')
  await user.click(await screen.findByRole('switch'))
  await waitFor(() => expect(screen.getByRole('switch')).toBeChecked())
  expect(screen.getByText('Connected')).toBeVisible()
  expect(request).toHaveBeenCalledTimes(1)
})

test('a manual check displays its result without storing a second connection status', async () => {
  const user = userEvent.setup()
  const server = {
    ...market,
    has_connection: true,
    authorization_status: 'authorized',
    status: 'connected',
  }
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [server], total: 1, mine_total: 1 } },
  })
  let finish!: () => void
  let release = new Promise<void>((resolve) => {
    finish = resolve
  })
  const request = vi.spyOn(api, 'request').mockImplementation(async () => {
    await release
    return { data: { success: true, data: null } }
  })
  await renderMarketplace('mine')
  const row = within(await screen.findByRole('article', { name: market.name }))
  expect(row.getByRole('switch')).toBeChecked()
  expect(row.getByText('Connected')).toBeVisible()
  await user.click(row.getByRole('button', { name: market.name }))
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.queryByText('Connection health')).not.toBeInTheDocument()
  expect(dialog.queryByText('Last check time')).not.toBeInTheDocument()
  const check = dialog.getByRole('button', { name: 'Check connection' })
  check.focus()
  await user.keyboard('{Enter}')
  expect(
    await dialog.findByRole('button', { name: 'Checking connection…' })
  ).toBeDisabled()
  expect(
    dialog.getByRole('button', { name: 'Delete authorization' })
  ).toBeDisabled()
  finish()
  expect(await dialog.findByText('Connection successful')).toBeVisible()
  expect(dialog.queryByText('Check failed')).not.toBeInTheDocument()
  expect(request).toHaveBeenCalledTimes(1)
  expect(request).toHaveBeenCalledWith(
    expect.objectContaining({
      method: 'POST',
      url: '/api/mcp/connections/market/check',
    })
  )
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(row.getByRole('img', { name: 'Connected' })).toHaveClass('bg-success')
  await user.click(row.getByRole('button', { name: market.name }))
  const reopened = within(await screen.findByRole('dialog'))
  expect(reopened.queryByText('Connection successful')).not.toBeInTheDocument()

  // Closing a dialog does not cancel a check or permit a concurrent change.
  release = new Promise<void>((resolve) => {
    finish = resolve
  })
  await user.click(reopened.getByRole('button', { name: 'Check connection' }))
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(row.getByRole('switch')).toHaveAttribute('aria-disabled', 'true')
  finish()
  await waitFor(() =>
    expect(row.getByRole('switch')).not.toHaveAttribute('aria-disabled', 'true')
  )
  await user.click(row.getByRole('button', { name: market.name }))
  const latest = within(await screen.findByRole('dialog'))
  expect(latest.queryByText('Connection successful')).not.toBeInTheDocument()
})

test('an invalid grant opens details for explicit deletion without starting OAuth', async () => {
  const user = userEvent.setup()
  const server = {
    ...market,
    has_connection: true,
    status: 'reauthorize',
    authorization_status: 'reauthorize',
  }
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [server], total: 1, mine_total: 1 } },
  })
  const request = vi.spyOn(api, 'request')
  await renderMarketplace('mine')
  await user.click(await screen.findByRole('switch'))
  const dialog = within(await screen.findByRole('dialog'))
  expect(
    dialog.getByRole('button', { name: 'Delete authorization' })
  ).toBeEnabled()
  expect(
    dialog.queryByRole('button', { name: 'Check connection' })
  ).not.toBeInTheDocument()
  expect(request).not.toHaveBeenCalled()
})
