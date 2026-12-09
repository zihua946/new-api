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
import { Check, Pencil, Plus, Plug, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

import type { MCPServer } from './api'
import { MCPConnectionControls } from './connection-controls'

interface ServerCardProps {
  server: MCPServer
  market: boolean
  pending: boolean
  onAdd: () => void
  onToggle: (enabled: boolean) => void
  onRemove: () => void
  onReset: () => void
  onEdit: () => void
  onDetails: () => void
}

export function ServerCard(props: ServerCardProps) {
  const { t } = useTranslation()
  const personal = props.server.source === 'personal'
  let status = t('Not authorized')
  if (props.server.authorization_status === 'not_required') {
    status = t('No authorization required')
  }
  if (props.server.authorization_status === 'authorized') {
    status = t('Authorized')
  }
  if (props.server.authorization_status === 'reauthorize') {
    status = t('Authorization required again')
  }
  if (props.server.check_status === 'error') status = t('Connection failed')
  if (!props.server.enabled) status = t('Service unavailable')
  const hoverAction =
    'opacity-100 transition-opacity [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100 [@media(hover:hover)]:group-focus-within:opacity-100'
  return (
    <article
      aria-label={props.server.name}
      className='group hover:bg-muted/70 focus-within:bg-muted/70 flex min-w-0 flex-wrap items-center gap-3 rounded-2xl p-4 transition-colors sm:flex-nowrap'
    >
      <div className='bg-muted relative flex size-12 shrink-0 items-center justify-center rounded-2xl'>
        <Plug aria-hidden='true' className='text-muted-foreground size-6' />
        {!props.market && (
          <span
            role='img'
            aria-label={status}
            className={cn(
              'border-background absolute -top-1 -right-1 size-3 rounded-full border-2 bg-muted-foreground',
              props.server.check_status === 'ok' &&
                props.server.enabled &&
                'bg-success',
              props.server.check_status === 'error' && 'bg-destructive'
            )}
          />
        )}
      </div>
      <div className='min-w-0 flex-1'>
        <Button
          variant='link'
          onClick={props.onDetails}
          className='h-auto max-w-full justify-start p-0 text-left text-base break-words whitespace-normal'
        >
          {props.server.name}
        </Button>
        {props.server.description && (
          <p className='text-muted-foreground mt-1 line-clamp-2 text-sm break-words'>
            {props.server.description}
          </p>
        )}
        {!props.market && (
          <p className='text-muted-foreground mt-1 text-xs' aria-live='polite'>
            {status}
          </p>
        )}
      </div>
      <div className='ml-auto flex shrink-0 items-center gap-2'>
        {props.market ? (
          <Button
            size='icon'
            variant='ghost'
            className='rounded-full'
            disabled={props.pending || props.server.has_connection}
            aria-label={
              props.server.has_connection
                ? t('Added to My MCP servers')
                : t('Add {{name}} to My MCP servers', {
                    name: props.server.name,
                  })
            }
            onClick={props.onAdd}
          >
            {props.server.has_connection ? (
              <Check aria-hidden='true' />
            ) : (
              <Plus aria-hidden='true' />
            )}
          </Button>
        ) : (
          <>
            <Button
              size='icon'
              variant='ghost'
              className={cn(hoverAction, 'text-destructive')}
              aria-label={t('Remove {{name}}', { name: props.server.name })}
              disabled={props.pending}
              onClick={props.onRemove}
            >
              <Trash2 aria-hidden='true' />
            </Button>
            <MCPConnectionControls
              server={props.server}
              pending={props.pending}
              showReset={personal}
              onToggle={props.onToggle}
              onReset={props.onReset}
            >
              {personal && (
                <Button
                  size='icon'
                  variant='ghost'
                  className={hoverAction}
                  aria-label={t('Edit {{name}}', { name: props.server.name })}
                  disabled={props.pending}
                  onClick={props.onEdit}
                >
                  <Pencil aria-hidden='true' />
                </Button>
              )}
            </MCPConnectionControls>
          </>
        )}
      </div>
    </article>
  )
}
