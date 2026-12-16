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
  CirclePause,
  KeyRound,
  Unplug,
  type LucideIcon,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type { StatusVariant } from '@/components/status-badge'

import type { MCPServer } from './api'

interface ConnectionStatus {
  variant: Extract<StatusVariant, 'neutral' | 'success' | 'warning'>
  icon: LucideIcon
  label: string
}

export function useConnectionStatus(server: MCPServer): ConnectionStatus {
  const { t } = useTranslation()
  if (server.status === 'unavailable' || !server.enabled) {
    return { variant: 'neutral', icon: Unplug, label: t('Service unavailable') }
  }
  if (server.status === 'paused') {
    return { variant: 'neutral', icon: CirclePause, label: t('Paused') }
  }
  if (server.status === 'reauthorize') {
    return {
      variant: 'warning',
      icon: KeyRound,
      label: t('Authorization required again'),
    }
  }
  if (server.status === 'connected') {
    return { variant: 'success', icon: CircleCheck, label: t('Connected') }
  }
  return { variant: 'neutral', icon: Unplug, label: t('Not connected') }
}
