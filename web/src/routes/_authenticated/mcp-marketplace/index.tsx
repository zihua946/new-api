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
import { createFileRoute } from '@tanstack/react-router'
import { z } from 'zod'

import { MCPPage } from '@/features/mcp'

export const Route = createFileRoute('/_authenticated/mcp-marketplace/')({
  validateSearch: z.object({
    mcp_request: z
      .string()
      .regex(/^[a-zA-Z0-9_-]{43}$/)
      .optional()
      .catch(undefined),
    tab: z.enum(['marketplace', 'mine']).optional().catch(undefined),
    // TanStack Router JSON-parses numeric query values before validation.
    server: z
      .union([z.string(), z.number().int()])
      .transform(String)
      .pipe(z.string().regex(/^[a-z0-9]{8}$/))
      .optional()
      .catch(undefined),
    oauth: z.enum(['success', 'partial', 'failed']).optional().catch(undefined),
  }),
  component: () => <MCPPage admin={false} />,
})
