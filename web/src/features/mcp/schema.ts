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
import { z } from 'zod'

export const serverSchema = z.object({
  name: z
    .string()
    .trim()
    .min(1, 'MCP server name must contain 1 to 200 characters.')
    .max(200, 'MCP server name must contain 1 to 200 characters.'),
  url: z
    .url('Invalid MCP endpoint.')
    .refine((value) => /^https?:\/\//.test(value), 'Invalid MCP endpoint.'),
  timeout: z
    .number()
    .int()
    .min(1, 'MCP timeout must be between 1 and 600 seconds.')
    .max(600, 'MCP timeout must be between 1 and 600 seconds.'),
  enabled: z.boolean(),
  headers: z.string().refine((value) => {
    try {
      return z.record(z.string(), z.string()).safeParse(JSON.parse(value))
        .success
    } catch {
      return false
    }
  }, 'Headers must be a JSON object with string values.'),
  replace_headers: z.boolean(),
})

export type ServerFormValues = z.infer<typeof serverSchema>

export function importServerNames(value: string): string[] {
  const config = z
    .object({
      mcpServers: z.record(
        z.string(),
        z
          .object({
            type: z.enum(['http', 'streamable-http']).optional(),
            url: z.url().refine((url) => /^https?:\/\//.test(url)),
            headers: z.record(z.string(), z.string()).optional(),
            timeout: z.number().int().min(1).max(600).optional(),
          })
          .strict()
      ),
    })
    .strict()
    .parse(JSON.parse(value))
  const names = Object.keys(config.mcpServers)
  if (
    !names.length ||
    names.length > 50 ||
    names.some((name) => !name.trim() || name.length > 200)
  ) {
    throw new Error(
      'Provide a JSON mcpServers object containing 1 to 50 servers.'
    )
  }
  return names
}
