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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, test, vi } from 'vitest'

import { importServerNames } from '../schema'
import { ImportDialog, ServerDialog } from '../server-dialog'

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
  await user.click(screen.getByRole('button', { name: 'Save' }))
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
  await user.click(screen.getByRole('button', { name: 'Save' }))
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

test('editing preserves saved secrets unless replacement is explicitly selected and blocks pending actions', async () => {
  const onSave = vi.fn().mockResolvedValue(undefined)
  const props = {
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
      has_client: true,
    },
  }
  const { rerender } = render(<ServerDialog {...props} />)
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1))
  expect(onSave.mock.calls[0][0]).not.toHaveProperty('headers')
  expect(onSave.mock.calls[0][0]).not.toHaveProperty('oauth_client')
  expect(onSave.mock.calls[0][0]).toHaveProperty('revision', 'revision')
  rerender(<ServerDialog {...props} pending />)
  expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
  expect(screen.getByRole('textbox', { name: 'Server URL' })).toBeDisabled()
})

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
