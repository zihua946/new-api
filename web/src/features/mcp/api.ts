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
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

export interface MCPServer {
  id: string
  name: string
  type: string
  gateway_url: string
  status:
    | 'connected'
    | 'disconnected'
    | 'reauthorize'
    | 'paused'
    | 'unavailable'
  source?: 'marketplace' | 'personal'
  description?: string
  authorization_status?:
    | 'not_required'
    | 'unauthorized'
    | 'authorized'
    | 'reauthorize'
  check_status?: 'unknown' | 'ok' | 'error'
  checked_at?: number
  check_error?: string
  check_duration_ms?: number
  header_names?: string[]
  headers?: Record<string, string>
  enabled: boolean
  url?: string
  auth_mode?: string
  timeout?: number
  revision?: string
  has_connection?: boolean
  scope_upgrade_required?: boolean
  has_headers: boolean
  has_client: boolean
}

export interface MCPPage {
  items: MCPServer[]
  total: number
  mine_total: number
}

export async function listServers(
  admin: boolean,
  page: number,
  search: string,
  mine = false
): Promise<MCPPage> {
  let resource = mine ? 'connections' : 'marketplace'
  if (admin) resource = 'servers'
  const response = await api.get(`/api/mcp/${resource}`, {
    params: { page, search },
  })
  return requireServerSuccess(response.data).data
}

export async function mutationDigest(body: string): Promise<string> {
  const hash = await crypto.subtle.digest(
    'SHA-256',
    new TextEncoder().encode(body)
  )
  return Array.from(new Uint8Array(hash), (byte) =>
    byte.toString(16).padStart(2, '0')
  ).join('')
}

export async function mutateServer(
  method: 'POST' | 'PUT' | 'DELETE',
  path: string,
  body: string,
  proof?: string
): Promise<{
  checked?: boolean
  authorization_url?: string
  id?: string
  ids?: string[]
}> {
  const response = await api.request({
    method,
    url: path,
    data: body,
    singleUseAuthorization: true,
    headers: {
      'Content-Type': 'application/json',
      'X-MCP-Request': '1',
      ...(proof ? { 'X-Security-Proof': proof } : {}),
    },
  })
  return requireServerSuccess(response.data).data ?? {}
}

export async function serverDetails(
  id: string,
  admin: boolean
): Promise<MCPServer> {
  const response = await api.get(
    `/api/mcp/${admin ? 'servers' : 'personal'}/${id}`
  )
  return requireServerSuccess(response.data).data
}
