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
import {
  CircleCheck,
  CircleDashed,
  CirclePause,
  CircleX,
  KeyRound,
  Timer,
  TriangleAlert,
  Unplug,
  type LucideIcon,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type { StatusVariant } from '@/components/status-badge'

import type { MCPServer } from './api'

interface ConnectionHealth {
  variant: Extract<StatusVariant, 'neutral' | 'success' | 'warning' | 'danger'>
  icon: LucideIcon
  label: string
  reason?: string
}

// The switch controls access. A failed probe must remain visible while access
// is enabled, and a previous successful check cannot override a pause.
export function useConnectionHealth(server: MCPServer): ConnectionHealth {
  const { t } = useTranslation()
  if (server.status === 'unavailable' || !server.enabled) {
    return { variant: 'neutral', icon: Unplug, label: t('Service unavailable') }
  }
  if (server.status === 'paused') {
    return { variant: 'neutral', icon: CirclePause, label: t('Paused') }
  }
  if (
    server.status === 'connected' &&
    server.scope_upgrade_required &&
    (server.check_status !== 'error' || server.check_error === 'authorization')
  ) {
    return {
      variant: 'warning',
      icon: KeyRound,
      label: t('Additional permissions required'),
    }
  }
  if (
    server.status === 'reauthorize' ||
    server.check_error === 'authorization'
  ) {
    return {
      variant: 'warning',
      icon: KeyRound,
      label: t('Authorization required again'),
    }
  }
  if (server.check_status === 'error') {
    switch (server.check_error) {
      case 'timeout':
        return {
          variant: 'warning',
          icon: Timer,
          label: t('Check timed out'),
          reason: t('MCP upstream request timed out.'),
        }
      case 'rate_limited':
        return {
          variant: 'warning',
          icon: TriangleAlert,
          label: t('Rate limited'),
          reason: t('Too many requests'),
        }
      case 'upstream':
        return {
          variant: 'warning',
          icon: TriangleAlert,
          label: t('Upstream unavailable'),
          reason: t('MCP upstream request failed.'),
        }
      case 'unsupported_version':
        return {
          variant: 'danger',
          icon: CircleX,
          label: t('Check failed'),
          reason: t('Unsupported MCP protocol version.'),
        }
      case 'protocol':
        return {
          variant: 'danger',
          icon: CircleX,
          label: t('Check failed'),
          reason: t('Invalid MCP protocol response.'),
        }
      case 'access_denied':
        return {
          variant: 'danger',
          icon: CircleX,
          label: t('Check failed'),
          reason: t('MCP upstream access denied.'),
        }
      default:
        return {
          variant: 'danger',
          icon: CircleX,
          label: t('Check failed'),
          reason: t('MCP connection check failed.'),
        }
    }
  }
  if (server.status === 'disconnected') {
    return { variant: 'neutral', icon: Unplug, label: t('Not connected') }
  }
  if (server.check_status === 'ok') {
    return { variant: 'success', icon: CircleCheck, label: t('Healthy') }
  }
  return { variant: 'neutral', icon: CircleDashed, label: t('Not checked') }
}
