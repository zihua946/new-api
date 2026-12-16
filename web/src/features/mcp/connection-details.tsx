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
import { RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'

import type { MCPServer } from './api'
import { useConnectionStatus } from './use-connection-status'

export function ConnectionDetails(props: {
  server: MCPServer
  onClose: () => void
  onCheck?: () => void
  onDeleteAuthorization?: () => void
  pending?: boolean
  checkStatus?: 'idle' | 'pending' | 'success' | 'error'
}) {
  const { t } = useTranslation()
  const status = useConnectionStatus(props.server)
  const checking = props.checkStatus === 'pending'
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={props.server.name}
      description={props.server.description}
      footer={
        props.onDeleteAuthorization &&
        (props.server.authorization_status === 'authorized' ||
          props.server.authorization_status === 'reauthorize') && (
          <Button
            variant='destructive'
            size='sm'
            disabled={props.pending}
            onClick={props.onDeleteAuthorization}
          >
            {t('Delete authorization')}
          </Button>
        )
      }
    >
      <div className='flex flex-col gap-4'>
        <dl className='flex flex-wrap items-center justify-between gap-3 text-sm'>
          <dt>{t('Connection status')}</dt>
          <dd aria-label={t('Connection status')} aria-live='polite'>
            <StatusBadge
              type='text'
              variant={status.variant}
              icon={status.icon}
              copyable={false}
            >
              {status.label}
            </StatusBadge>
          </dd>
        </dl>
        {props.onDeleteAuthorization &&
          props.server.status === 'reauthorize' && (
            <p className='text-muted-foreground text-sm'>
              {t(
                'Delete the saved authorization, then reconnect to authorize again.'
              )}
            </p>
          )}
        {props.onCheck &&
          props.server.enabled &&
          props.server.status === 'connected' && (
            <div className='flex flex-wrap items-center gap-2 text-sm'>
              <Button
                size='sm'
                variant='outline'
                onClick={props.onCheck}
                disabled={props.pending}
                aria-busy={checking}
              >
                <RefreshCw
                  data-icon='inline-start'
                  aria-hidden='true'
                  className={checking ? 'motion-safe:animate-spin' : undefined}
                />
                {checking ? t('Checking connection…') : t('Check connection')}
              </Button>
              <span role='status'>
                {props.checkStatus === 'success' && t('Connection successful')}
                {props.checkStatus === 'error' && t('Check failed')}
              </span>
            </div>
          )}
        <div className='flex min-w-0 items-center gap-2'>
          <code className='min-w-0 flex-1 text-xs break-all'>
            {props.server.gateway_url}
          </code>
          <CopyButton
            value={props.server.gateway_url}
            tooltip={t('Copy gateway URL')}
          />
        </div>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Connect a server, then use its gateway URL with your platform API key. All your active API keys can access your connected servers.'
          )}
        </p>
      </div>
    </Dialog>
  )
}
