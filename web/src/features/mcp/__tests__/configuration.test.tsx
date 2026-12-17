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

import { ConnectionDetails } from '../connection-details'
import { importServerNames, parseHeaders } from '../schema'
import { ServerCard } from '../server-card'
import { EditServerDialog, ImportDialog, ServerDialog } from '../server-dialog'

const savedServer = {
  id: 'personal',
  name: 'Tools',
  type: 'streamable-http',
  enabled: true,
  status: 'connected' as const,
  source: 'personal' as const,
  url: 'https://example.com/mcp',
  timeout: 60,
  revision: 'latest',
  gateway_url: 'https://gateway.example/mcp/personal',
  headers: { Authorization: 'Bearer upstream-secret' },
}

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
        ...savedServer,
        name: 'Credit',
        auth_mode: 'oauth',
        revision: 'revision',
      },
    }
    const { rerender } = render(<ServerDialog {...props} />)
    expect(screen.getByRole('textbox', { name: 'Header value' })).toHaveValue(
      'Bearer upstream-secret'
    )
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
        ...savedServer,
        name: 'My tools',
        timeout: 120,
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
      server={savedServer}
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

test('the personal switch accepts keyboard input only when idle', async () => {
  const user = userEvent.setup()
  const props = {
    server: { ...savedServer, status: 'disconnected' as const },
    market: false,
    onAdd: vi.fn(),
    onToggle: vi.fn(),
    onDetails: vi.fn(),
    onEdit: vi.fn(),
    onRemove: vi.fn(),
  }
  const { rerender } = render(<ServerCard {...props} pending={false} />)
  const toggle = screen.getByRole('switch', { name: 'Connect: Tools' })
  expect(toggle).not.toBeChecked()
  toggle.focus()
  await user.keyboard(' ')
  expect(props.onToggle).toHaveBeenCalledWith(true)
  rerender(<ServerCard {...props} pending />)
  await user.click(toggle)
  expect(props.onToggle).toHaveBeenCalledOnce()
})

test('read-only details allow copying the gateway URL and omit connection actions', async () => {
  const user = userEvent.setup()
  const clipboard = vi.spyOn(navigator.clipboard, 'writeText')
  render(
    <ConnectionDetails
      server={{
        ...savedServer,
        authorization_status: 'authorized',
        has_connection: true,
      }}
      onClose={vi.fn()}
    />
  )
  expect(screen.queryByText('Copy configuration')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Delete authorization' })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Copy gateway URL' }))
  await waitFor(() =>
    expect(clipboard).toHaveBeenCalledWith(
      'https://gateway.example/mcp/personal'
    )
  )
})

test.each([
  ['connected', 'Connected'],
  ['paused', 'Paused'],
  ['disconnected', 'Not connected'],
  ['reauthorize', 'Authorization required again'],
  ['unavailable', 'Service unavailable'],
] as const)('connection details for %s show %s', (status, expected) => {
  render(
    <ConnectionDetails server={{ ...savedServer, status }} onClose={vi.fn()} />
  )
  expect(
    screen.getByRole('definition', { name: 'Connection status' })
  ).toHaveTextContent(expected)
})

test.each(['success', 'failure'] as const)(
  'editing starts with fresh details and preserves the draft after a refresh (%s)',
  async (outcome) => {
    const user = userEvent.setup()
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const key = ['mcp', 'details', undefined, undefined, 'personal']
    client.setQueryData(key, {
      ...savedServer,
      name: 'Cached',
      revision: 'old',
    })
    const server = { ...savedServer, name: 'Original', revision: 'original' }
    let load!: () => void
    const initial = new Promise<void>((resolve) => {
      load = resolve
    })
    const get = vi.spyOn(api, 'get').mockImplementationOnce(async () => {
      await initial
      return { data: { success: true, data: server } }
    })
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
    expect(
      screen.queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument()
    load()
    const name = await screen.findByRole('textbox', { name: 'Server name' })
    expect(name).toHaveValue('Original')
    await user.clear(name)
    await user.type(name, 'My draft')
    if (outcome === 'success') {
      get.mockResolvedValueOnce({
        data: {
          success: true,
          data: { ...server, name: 'Concurrent edit', revision: 'newer' },
        },
      })
    } else {
      get.mockRejectedValueOnce(new Error('Temporary network failure'))
    }
    await act(async () => client.invalidateQueries({ queryKey: key }))
    expect(get).toHaveBeenCalledTimes(2)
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
    await waitFor(() => expect(client.getQueryData(key)).toBeUndefined())
    client.clear()
  }
)
