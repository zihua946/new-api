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

import { dotColorMap, StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'

import type { MCPServer } from './api'
import { useConnectionStatus } from './use-connection-status'

interface ServerCardProps {
  server: MCPServer
  market: boolean
  pending: boolean
  onAdd: () => void
  onToggle: (enabled: boolean) => void
  onRemove: () => void
  onEdit: () => void
  onDetails: () => void
}

export function ServerCard(props: ServerCardProps) {
  const { t } = useTranslation()
  const personal = props.server.source === 'personal'
  const status = useConnectionStatus(props.server)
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
            aria-label={status.label}
            className={cn(
              'border-background absolute -top-1 -right-1 size-3 rounded-full border-2',
              status.variant === 'neutral'
                ? 'bg-muted-foreground'
                : dotColorMap[status.variant]
            )}
          />
        )}
      </div>
      <div className='min-w-0 flex-1 basis-32'>
        <Button
          variant='link'
          onClick={props.onDetails}
          className='h-auto max-w-full justify-start p-0 text-left text-base break-words whitespace-normal'
        >
          {props.server.name}
        </Button>
        {!props.market && (
          <div className='mt-1 flex'>
            <StatusBadge
              variant={status.variant}
              icon={status.icon}
              type='text'
              className='text-xs leading-normal break-words whitespace-normal'
              copyable={false}
            >
              <span className='text-foreground'>{status.label}</span>
            </StatusBadge>
          </div>
        )}
        {props.server.description && (
          <p className='text-muted-foreground mt-1 line-clamp-2 text-sm break-words'>
            {props.server.description}
          </p>
        )}
      </div>
      <div className='ml-auto flex max-w-full items-center gap-2'>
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
            <div className='flex flex-wrap items-center justify-end gap-3'>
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
              <Switch
                aria-label={`${t('Connect')}: ${props.server.name}`}
                checked={props.server.status === 'connected'}
                disabled={props.pending || !props.server.enabled}
                className='data-checked:bg-success'
                onCheckedChange={(checked) => props.onToggle(checked)}
              />
            </div>
          </>
        )}
      </div>
    </article>
  )
}
