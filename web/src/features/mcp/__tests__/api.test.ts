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
import { webcrypto } from 'node:crypto'

import { expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import {
  listServers,
  mutateServer,
  mutationDigest,
  serverDetails,
} from '../api'

test('failed business responses reject both marketplace queries and mutations', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: false, message: 'MCP server is unavailable.' },
  })
  vi.spyOn(api, 'request').mockResolvedValue({
    data: {
      success: false,
      message: 'MCP configuration changed. Reload and try again.',
    },
  })
  await expect(listServers(false, 1, '')).rejects.toThrow()
  await expect(
    mutateServer('POST', '/api/mcp/servers', '{}', 'proof')
  ).rejects.toThrow()
})

test('mutations hash the exact body and mark the proof as single-use for the shared HTTP client', async () => {
  vi.stubGlobal('crypto', webcrypto)
  const request = vi.spyOn(api, 'request').mockResolvedValue({
    data: {
      success: true,
      data: { authorization_url: 'https://issuer.example/authorize' },
    },
  })
  expect(await mutationDigest('{}')).toBe(
    '44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a'
  )
  await expect(
    mutateServer('POST', '/api/mcp/connections/server', '{}', 'proof')
  ).resolves.toEqual({ authorization_url: 'https://issuer.example/authorize' })
  expect(request).toHaveBeenCalledWith(
    expect.objectContaining({
      data: '{}',
      singleUseAuthorization: true,
      headers: {
        'Content-Type': 'application/json',
        'X-MCP-Request': '1',
        'X-Security-Proof': 'proof',
      },
    })
  )
  vi.unstubAllGlobals()
})

test('marketplace connection mutations send CSRF headers without a password proof', async () => {
  const request = vi
    .spyOn(api, 'request')
    .mockResolvedValue({ data: { success: true, data: {} } })
  await mutateServer('PUT', '/api/mcp/connections/server', '{"enabled":false}')
  expect(request).toHaveBeenCalledWith(
    expect.objectContaining({
      method: 'PUT',
      data: '{"enabled":false}',
      headers: { 'Content-Type': 'application/json', 'X-MCP-Request': '1' },
    })
  )
})

test('my servers and personal details use separate owner-scoped endpoints', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [], total: 0, mine_total: 0 } },
  })
  await listServers(false, 2, 'Tools', true)
  await serverDetails('personal', false)
  expect(get.mock.calls.map(([url]) => url)).toEqual([
    '/api/mcp/connections',
    '/api/mcp/personal/personal',
  ])
  expect(get.mock.calls[0][1]?.params).toEqual({ page: 2, search: 'Tools' })
})
