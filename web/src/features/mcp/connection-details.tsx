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
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'

import type { MCPServer } from './api'

export function ConnectionDetails(props: {
  server: MCPServer
  onClose: () => void
}) {
  const { t } = useTranslation()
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
    >
      <div className='flex flex-col gap-4'>
        <dl className='grid grid-cols-2 gap-3 text-sm'>
          <dt>{t('Authorization status')}</dt>
          <dd>{authorization}</dd>
          <dt>{t('Connection status')}</dt>
          <dd aria-live='polite'>{connection}</dd>
        </dl>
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
