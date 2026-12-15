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
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { MCPConnectionControls } from '../connection-controls'
import { ConnectionDetails } from '../connection-details'
import { importServerNames, parseHeaders } from '../schema'
import { ServerCard } from '../server-card'
import { EditServerDialog, ImportDialog, ServerDialog } from '../server-dialog'

test('creating a server rejects missing fields and submits the entered remote configuration', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <ServerDialog
      hidden={false}
      pending={false}
      onClose={vi.fn()}
      onSave={onSave}
    />
  )
  expect(
    screen.queryByRole('combobox', { name: 'Authentication' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('checkbox', {
      name: 'Configure or replace OAuth client',
    })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Add' }))
  expect(await screen.findAllByRole('alert')).toHaveLength(2)
  expect(onSave).not.toHaveBeenCalled()
  expect(screen.getByRole('textbox', { name: 'Server name' })).toHaveAttribute(
    'aria-invalid',
    'true'
  )
  await user.type(
    screen.getByRole('textbox', { name: 'Server name' }),
    'Credit'
  )
  await user.type(
    screen.getByRole('textbox', { name: 'Server URL' }),
    'https://example.com/mcp'
  )
  await user.click(screen.getByRole('button', { name: 'Add' }))
  await waitFor(() =>
    expect(onSave).toHaveBeenCalledWith({
      name: 'Credit',
      type: 'streamable-http',
      url: 'https://example.com/mcp',
      auth_mode: 'auto',
      timeout: 60,
      enabled: true,
      headers: {},
      revision: undefined,
    })
  )
})

test.each([false, true])(
  'editing with admin=%s shows and copies saved headers and blocks pending actions',
  async (admin) => {
    const user = userEvent.setup()
    const clipboard = vi.spyOn(navigator.clipboard, 'writeText')
    const onSave = vi.fn().mockResolvedValue(undefined)
    const props = {
      admin,
      hidden: false,
      pending: false,
      onClose: vi.fn(),
      onSave,
      server: {
        id: 'server',
        name: 'Credit',
        url: 'https://example.com/mcp',
        type: 'streamable-http',
        auth_mode: 'oauth',
        timeout: 60,
        enabled: true,
        status: 'disconnected' as const,
        revision: 'revision',
        gateway_url: 'https://gateway.example/mcp/server',
        has_headers: true,
        headers: { Authorization: 'Bearer upstream-secret' },
        has_client: true,
      },
    }
    const { rerender } = render(<ServerDialog {...props} />)
    expect(screen.getByRole('textbox', { name: 'Header value' })).toHaveValue(
      'Bearer upstream-secret'
    )
    expect(
      screen.queryByRole('button', { name: 'Replace saved headers' })
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Clear saved headers' })
    ).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Add Header' })).toBeEnabled()
    expect(screen.getByLabelText('JSON preview')).toHaveTextContent(
      'Bearer upstream-secret'
    )
    await user.click(screen.getByRole('button', { name: 'Copy configuration' }))
    await waitFor(() => expect(clipboard).toHaveBeenCalled())
    expect(
      JSON.parse(clipboard.mock.calls[0][0]).mcpServers.Credit
    ).toMatchObject({ url: props.server.url, headers: props.server.headers })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1))
    expect(onSave.mock.calls[0][0]).toHaveProperty(
      'headers',
      props.server.headers
    )
    expect(onSave.mock.calls[0][0]).not.toHaveProperty('oauth_client')
    expect(onSave.mock.calls[0][0]).toHaveProperty('revision', 'revision')
    rerender(<ServerDialog {...props} pending />)
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    expect(screen.getByRole('textbox', { name: 'Server URL' })).toBeDisabled()
  }
)

test('import accepts remote servers and rejects local commands, unsupported fields and invalid values', () => {
  expect(
    importServerNames(
      JSON.stringify({
        mcpServers: {
          Credit: { type: 'streamable-http', url: 'https://example.com/mcp' },
          Search: {
            url: 'https://example.com/search',
            headers: { Authorization: 'Bearer example' },
            timeout: 120,
          },
        },
      })
    )
  ).toEqual(['Credit', 'Search'])
  for (const value of [
    '{}',
    '{',
    '{"mcpServers":{}}',
    '{"mcpServers":{"local":{"command":"npx"}}}',
    '{"mcpServers":{"bad":{"url":"file:///etc/passwd"}}}',
    '{"mcpServers":{"bad":{"url":"https://example.com","timeout":601}}}',
    '{"mcpServers":{"bad":{"url":"https://example.com","headers":{"test":4}}}}',
  ]) {
    expect(() => importServerNames(value)).toThrow()
  }
})

test('an empty import disables submission and presents an accessible editor', () => {
  render(
    <ImportDialog
      hidden={false}
      pending={false}
      onClose={vi.fn()}
      onImport={vi.fn()}
    />
  )
  expect(screen.getByRole('button', { name: 'Import' })).toBeDisabled()
  expect(
    screen.getByRole('textbox', { name: 'MCP JSON configuration' })
  ).toBeVisible()
})

test('the connection switch pauses without resetting, resumes saved credentials and disables pending actions', async () => {
  const user = userEvent.setup()
  const onToggle = vi.fn()
  const onReset = vi.fn()
  const server = {
    id: 'server',
    name: 'Credit',
    type: 'streamable-http',
    gateway_url: 'https://gateway.example/mcp/server',
    enabled: true,
    has_headers: false,
    has_client: true,
    has_connection: true,
    status: 'connected' as const,
  }
  const { rerender } = render(
    <MCPConnectionControls
      server={server}
      pending={false}
      onToggle={onToggle}
      onReset={onReset}
    />
  )
  const toggle = screen.getByRole('switch', { name: 'Connect: Credit' })
  expect(toggle).toBeChecked()
  await user.click(toggle)
  expect(onToggle).toHaveBeenLastCalledWith(false)
  expect(onReset).not.toHaveBeenCalled()
  rerender(
    <MCPConnectionControls
      server={{ ...server, status: 'paused' }}
      pending={false}
      onToggle={onToggle}
      onReset={onReset}
    />
  )
  expect(toggle).not.toBeChecked()
  toggle.focus()
  await user.keyboard(' ')
  expect(onToggle).toHaveBeenLastCalledWith(true)
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(onReset).toHaveBeenCalledOnce()
  rerender(
    <MCPConnectionControls
      server={server}
      pending
      onToggle={onToggle}
      onReset={onReset}
    />
  )
  expect(toggle).toHaveAttribute('aria-disabled', 'true')
  onToggle.mockClear()
  await user.click(toggle)
  expect(onToggle).not.toHaveBeenCalled()
  expect(screen.getByRole('button', { name: 'Reset' })).toBeDisabled()
})

test('additional permissions can be requested without resetting an active connection', async () => {
  const user = userEvent.setup()
  const server = {
    id: 'server',
    name: 'Files',
    type: 'streamable-http',
    gateway_url: 'https://gateway.example/mcp/server',
    enabled: true,
    status: 'connected' as const,
    has_headers: false,
    has_client: true,
    has_connection: true,
    scope_upgrade_required: true,
  }
  const props = { server, pending: false, onToggle: vi.fn(), onReset: vi.fn() }
  const { rerender } = render(<MCPConnectionControls {...props} />)
  const grant = screen.getByRole('button', { name: 'Grant more access' })
  grant.focus()
  await user.keyboard('{Enter}')
  expect(props.onToggle).toHaveBeenCalledWith(true)
  expect(props.onReset).not.toHaveBeenCalled()
  expect(screen.getByRole('switch')).toBeChecked()
  rerender(<MCPConnectionControls {...props} pending />)
  expect(grant).toBeDisabled()
  rerender(
    <MCPConnectionControls
      {...props}
      server={{ ...server, scope_upgrade_required: false }}
    />
  )
  expect(grant).not.toBeInTheDocument()
})

test('a server without a saved connection offers a switch but no reset action', () => {
  render(
    <MCPConnectionControls
      server={{
        id: 'new',
        name: 'New',
        type: 'streamable-http',
        gateway_url: 'https://gateway.example/mcp/new',
        enabled: true,
        has_headers: false,
        has_client: false,
        status: 'disconnected',
        has_connection: false,
      }}
      pending={false}
      onToggle={vi.fn()}
      onReset={vi.fn()}
    />
  )
  expect(screen.getByRole('switch', { name: 'Connect: New' })).not.toBeChecked()
  expect(
    screen.queryByRole('button', { name: 'Reset' })
  ).not.toBeInTheDocument()
})

test('changing the upstream URL clears old credentials from the form, preview and submission', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <ServerDialog
      hidden={false}
      pending={false}
      onClose={vi.fn()}
      onSave={onSave}
      server={{
        id: 'personal',
        name: 'My tools',
        source: 'personal',
        url: 'https://example.com/mcp',
        type: 'streamable-http',
        timeout: 120,
        revision: 'latest',
        enabled: true,
        status: 'connected',
        gateway_url: '/mcp/personal',
        has_headers: true,
        has_client: false,
        header_names: ['Authorization'],
        headers: { Authorization: 'Bearer old-secret' },
      }}
    />
  )
  expect(screen.getByRole('textbox', { name: 'Server name' })).toHaveValue(
    'My tools'
  )
  expect(screen.getByRole('textbox', { name: 'Header value' })).toHaveValue(
    'Bearer old-secret'
  )
  await user.clear(
    screen.getByRole('spinbutton', { name: 'Timeout (seconds)' })
  )
  await user.clear(screen.getByRole('textbox', { name: 'Server URL' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Server URL' }),
    'https://example.com/updated'
  )
  expect(screen.getByLabelText('JSON preview')).toHaveTextContent(
    'https://example.com/updated'
  )
  expect(screen.getByLabelText('JSON preview')).not.toHaveTextContent(
    'old-secret'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() =>
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({
        timeout: 60,
        revision: 'latest',
        url: 'https://example.com/updated',
      })
    )
  )
  expect(onSave.mock.calls[0][0]).toHaveProperty('headers', {})
})

test('deleting the saved header submits an empty object and newly added rows reject duplicate names', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn().mockResolvedValue(undefined)
  render(
    <ServerDialog
      hidden={false}
      pending={false}
      onClose={vi.fn()}
      onSave={onSave}
      server={{
        id: 'personal',
        name: 'Tools',
        url: 'https://example.com/mcp',
        type: 'streamable-http',
        timeout: 60,
        revision: 'latest',
        enabled: true,
        status: 'connected',
        gateway_url: '/mcp/personal',
        has_headers: true,
        headers: { Authorization: 'Bearer remove-me' },
        has_client: false,
      }}
    />
  )
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  await user.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() =>
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ headers: {} })
    )
  )
  await user.click(screen.getByRole('button', { name: 'Add Header' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Header name' }),
    'Authorization'
  )
  await user.type(
    screen.getByRole('textbox', { name: 'Header value' }),
    'Bearer new'
  )
  await user.click(screen.getByRole('button', { name: 'Add Header' }))
  await user.type(
    screen.getAllByRole('textbox', { name: 'Header name' })[1],
    'authorization'
  )
  expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Header names must be unique'
  )
})

test('header paste accepts JSON and line pairs while rejecting duplicate names and invalid values', () => {
  expect(
    JSON.parse(parseHeaders('Authorization: Bearer token\nX-Client: office'))
  ).toEqual({ Authorization: 'Bearer token', 'X-Client': 'office' })
  expect(JSON.parse(parseHeaders('{"X-Key":"abc"}'))).toEqual({
    'X-Key': 'abc',
  })
  for (const text of [
    'Authorization: a\nauthorization: b',
    'missing colon',
    '{"X-Key":123}',
    'Bad Name: a',
  ]) {
    expect(() => parseHeaders(text)).toThrow()
  }
})

test('personal cards expose reset and edit while market cards offer membership actions without editing', async () => {
  const user = userEvent.setup()
  const onEdit = vi.fn()
  const onRemove = vi.fn()
  const onReset = vi.fn()
  const props = {
    server: {
      id: 'personal',
      name: 'Tools',
      source: 'personal' as const,
      type: 'streamable-http',
      timeout: 60,
      enabled: true,
      status: 'disconnected' as const,
      authorization_status: 'unauthorized' as const,
      gateway_url: '/mcp/personal',
      has_headers: false,
      has_client: false,
      has_connection: true,
    },
    market: false,
    pending: false,
    onAdd: vi.fn(),
    onToggle: vi.fn(),
    onDetails: vi.fn(),
    onEdit,
    onRemove,
    onReset,
  }
  const { rerender } = render(<ServerCard {...props} />)
  expect(screen.getByRole('img', { name: 'Not connected' })).toHaveClass(
    'bg-muted-foreground'
  )
  expect(screen.queryByText('Not authorized')).not.toBeInTheDocument()
  const edit = screen.getByRole('button', { name: 'Edit Tools' })
  edit.focus()
  await user.keyboard('{Enter}')
  expect(onEdit).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(onReset).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: 'Remove Tools' }))
  expect(onRemove).toHaveBeenCalledOnce()
  rerender(
    <ServerCard
      {...props}
      server={{ ...props.server, source: 'marketplace' }}
    />
  )
  expect(
    screen.queryByRole('button', { name: 'Edit Tools' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Reset' })
  ).not.toBeInTheDocument()
  rerender(<ServerCard {...props} market />)
  expect(screen.queryByRole('img')).not.toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: 'Added to My MCP servers' })
  ).toBeDisabled()
})

test('editing waits for fresh backend configuration before showing a cached server form', async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const previous = {
    id: 'personal',
    name: 'Cached',
    url: 'https://example.com/old',
    timeout: 60,
    revision: 'old',
    has_headers: false,
    has_client: false,
    enabled: true,
    status: 'connected',
    type: 'streamable-http',
    gateway_url: '/mcp/personal',
  }
  client.setQueryData(
    ['mcp', 'details', undefined, undefined, 'personal'],
    previous
  )
  let resolve: (value: unknown) => void = () => {}
  const response = new Promise((done) => {
    resolve = done
  })
  vi.spyOn(api, 'get').mockImplementation(
    () => response as ReturnType<typeof api.get>
  )
  const view = render(
    <QueryClientProvider client={client}>
      <EditServerDialog
        id='personal'
        hidden={false}
        pending={false}
        onClose={vi.fn()}
        onSave={vi.fn()}
      />
    </QueryClientProvider>
  )
  expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument()
  resolve({
    data: {
      success: true,
      data: {
        ...previous,
        name: 'Latest',
        revision: 'new',
        url: 'https://example.com/latest',
      },
    },
  })
  expect(
    await screen.findByRole('textbox', { name: 'Server name' })
  ).toHaveValue('Latest')
  expect(screen.getByRole('textbox', { name: 'Server URL' })).toHaveValue(
    'https://example.com/latest'
  )
  view.unmount()
  await waitFor(() =>
    expect(
      client.getQueryData(['mcp', 'details', undefined, undefined, 'personal'])
    ).toBeUndefined()
  )
  client.clear()
})

test('read-only details allow copying the gateway URL and omit connection actions', async () => {
  const user = userEvent.setup()
  const clipboard = vi.spyOn(navigator.clipboard, 'writeText')
  render(
    <ConnectionDetails
      server={{
        id: 'personal',
        name: 'Tools',
        type: 'streamable-http',
        enabled: true,
        status: 'connected',
        has_connection: true,
        has_headers: true,
        has_client: false,
        url: 'https://upstream.example/mcp',
        gateway_url: 'https://gateway.example/mcp/personal',
        headers: { Authorization: 'Bearer upstream-secret' },
      }}
      onClose={vi.fn()}
    />
  )
  expect(screen.queryByText('Copy configuration')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Check connection' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Reconnect' })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Copy gateway URL' }))
  await waitFor(() =>
    expect(clipboard).toHaveBeenCalledWith(
      'https://gateway.example/mcp/personal'
    )
  )
})

test.each([
  ['connected', 'error', 'Connected'],
  ['paused', 'ok', 'Not connected'],
  ['disconnected', 'ok', 'Not connected'],
  ['reauthorize', 'ok', 'Not connected'],
  ['unavailable', 'ok', 'Not connected'],
] as const)(
  'connection details for %s ignore the previous %s check and show %s',
  (status, checkStatus, expected) => {
    render(
      <ConnectionDetails
        server={{
          id: 'server',
          name: 'Tools',
          type: 'streamable-http',
          enabled: true,
          status,
          check_status: checkStatus,
          gateway_url: 'https://gateway.example/mcp/server',
          has_headers: false,
          has_client: false,
        }}
        onClose={vi.fn()}
      />
    )
    expect(
      screen.getByRole('definition', { name: 'Connection status' })
    ).toHaveTextContent(expected)
  }
)

test.each(['success', 'failure'] as const)(
  'a background details refresh ending in %s preserves the draft and original revision',
  async (outcome) => {
    const user = userEvent.setup()
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const server = {
      id: 'personal',
      name: 'Original',
      url: 'https://example.com/mcp',
      timeout: 60,
      revision: 'original',
      has_headers: false,
      has_client: false,
      enabled: true,
      status: 'connected',
      type: 'streamable-http',
      gateway_url: '/mcp/personal',
    }
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValue({ data: { success: true, data: server } })
    const onSave = vi.fn().mockResolvedValue(undefined)
    const view = render(
      <QueryClientProvider client={client}>
        <EditServerDialog
          id='personal'
          hidden={false}
          pending={false}
          onClose={vi.fn()}
          onSave={onSave}
        />
      </QueryClientProvider>
    )
    const name = await screen.findByRole('textbox', { name: 'Server name' })
    await user.clear(name)
    await user.type(name, 'My draft')
    let resolve!: (value: Awaited<ReturnType<typeof api.get>>) => void
    let reject!: (reason: Error) => void
    const response = new Promise<Awaited<ReturnType<typeof api.get>>>(
      (done, fail) => {
        resolve = done
        reject = fail
      }
    )
    get.mockReturnValueOnce(response)
    let refresh = Promise.resolve()
    act(() => {
      refresh = client.invalidateQueries({ queryKey: ['mcp', 'details'] })
    })
    await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
    expect(screen.getByRole('textbox', { name: 'Server name' })).toHaveValue(
      'My draft'
    )
    await act(async () => {
      if (outcome === 'success') {
        resolve({
          data: {
            success: true,
            data: { ...server, name: 'Concurrent edit', revision: 'newer' },
          },
        } as Awaited<ReturnType<typeof api.get>>)
      } else {
        reject(new Error('Temporary network failure'))
      }
      await refresh
    })
    expect(screen.getByRole('textbox', { name: 'Server name' })).toHaveValue(
      'My draft'
    )
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledWith(
        expect.objectContaining({ name: 'My draft', revision: 'original' })
      )
    )
    view.unmount()
    client.clear()
  }
)
