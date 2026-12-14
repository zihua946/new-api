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
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'

import type { MCPServer } from './api'

export function MCPConnectionControls(props: {
  server: MCPServer
  pending: boolean
  onToggle: (enabled: boolean) => void
  onReset: () => void
  showReset?: boolean
  children?: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className='flex flex-wrap items-center justify-end gap-3'>
      {props.server.scope_upgrade_required &&
        props.server.status === 'connected' && (
          <Button
            size='sm'
            className='rounded-full'
            disabled={props.pending || !props.server.enabled}
            onClick={() => props.onToggle(true)}
          >
            {t('Grant more access')}
          </Button>
        )}
      {(props.showReset ?? props.server.has_connection) && (
        <Button
          variant='secondary'
          size='sm'
          className='rounded-full'
          disabled={props.pending || !props.server.enabled}
          onClick={props.onReset}
        >
          {t('Reset')}
        </Button>
      )}
      {props.children}
      <Switch
        aria-label={`${t('Connect')}: ${props.server.name}`}
        checked={props.server.status === 'connected'}
        disabled={props.pending || !props.server.enabled}
        className='data-checked:bg-success'
        onCheckedChange={(checked) => props.onToggle(checked)}
      />
    </div>
  )
}
