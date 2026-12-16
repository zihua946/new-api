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

import { TimestampCell } from '@/components/activity-time-cell'
import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { MCPServer } from './api'
import { useConnectionHealth } from './use-connection-health'

export function ConnectionDetails(props: {
  server: MCPServer
  onClose: () => void
  onCheck?: () => void
  onDeleteAuthorization?: () => void
  pending?: boolean
  checking?: boolean
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const health = useConnectionHealth(props.server)
  let authorization = t('Not authorized')
  if (props.server.authorization_status === 'authorized') {
    authorization = t('Authorized')
  }
  if (props.server.authorization_status === 'not_required') {
    authorization = t('No authorization required')
  }
  if (props.server.authorization_status === 'reauthorize') {
    authorization = t('Authorization required again')
  }
  const connection =
    props.server.status === 'connected' ? t('Connected') : t('Not connected')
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
        <dl className='grid grid-cols-2 gap-3 text-sm'>
          <dt>{t('Authorization status')}</dt>
          <dd>{authorization}</dd>
          <dt>{t('Connection status')}</dt>
          <dd aria-label={t('Connection status')} aria-live='polite'>
            {connection}
          </dd>
        </dl>
        <section
          aria-label={t('Connection health')}
          className='bg-muted/50 flex flex-col gap-2 rounded-xl p-3 text-sm'
        >
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <div
              className='flex min-w-0 flex-wrap items-center gap-2'
              aria-live='polite'
            >
              <span>{t('Connection health')}</span>
              <StatusBadge
                type='text'
                variant={health.variant}
                icon={health.icon}
                copyable={false}
                className='leading-normal whitespace-normal'
              >
                <span className='text-foreground'>{health.label}</span>
              </StatusBadge>
            </div>
            {props.onCheck &&
              props.server.enabled &&
              props.server.status === 'connected' && (
                <Button
                  size='sm'
                  variant='outline'
                  onClick={props.onCheck}
                  disabled={props.pending}
                  aria-busy={props.checking}
                >
                  <RefreshCw
                    data-icon='inline-start'
                    aria-hidden='true'
                    className={
                      props.checking ? 'motion-safe:animate-spin' : undefined
                    }
                  />
                  {props.checking
                    ? t('Checking connection…')
                    : t('Check connection')}
                </Button>
              )}
          </div>
          {health.reason && <p>{health.reason}</p>}
          {!!props.server.checked_at && (
            <div className='text-muted-foreground flex flex-wrap items-center gap-x-2 gap-y-1 text-xs'>
              <span>{t('Last check time')}</span>
              <TimestampCell
                timestamp={props.server.checked_at}
                format='absolute'
                justNowLabel={t('Just now')}
              />
              {props.server.check_duration_ms != null && (
                <span className='border-l pl-2 tabular-nums'>
                  {t('{{value}} ms', {
                    value: formatNumber(props.server.check_duration_ms, locale),
                  })}
                </span>
              )}
            </div>
          )}
        </section>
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
