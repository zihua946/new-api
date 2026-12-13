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
import { useMutation, useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

interface ConsentDetails {
  app_id: string
  name: string
  host: string
  origin: string
}

async function consentRequest<T>(
  ticket: string,
  action: 'preview' | 'confirm' | 'cancel'
): Promise<T> {
  const response = await api.post(
    '/api/mcp/integration/consent',
    { ticket, action },
    {
      singleUseAuthorization: true,
      headers: { 'X-MCP-Request': '1' },
    }
  )
  return requireServerSuccess(response.data).data
}

export function IntegrationConsent(props: { ticket: string }) {
  const { t } = useTranslation()
  const user = useAuthStore((state) => state.auth.user)
  const preview = useQuery({
    queryKey: ['mcp', 'consent', user?.id, props.ticket],
    queryFn: () => consentRequest<ConsentDetails>(props.ticket, 'preview'),
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    meta: { errorToast: false },
  })
  const decision = useMutation({
    retry: false,
    mutationFn: async (action: 'confirm' | 'cancel') => {
      const result = await consentRequest<{
        authorization_url?: string
        return_url?: string
      }>(props.ticket, action)
      const target = new URL(
        result.authorization_url ?? result.return_url ?? ''
      )
      if (
        target.protocol !== 'https:' ||
        (result.return_url && target.origin !== preview.data?.origin)
      ) {
        throw new Error('Invalid MCP authorization response.')
      }
      window.location.replace(target.href)
    },
    meta: { errorToast: false },
  })
  if (window.top !== window.self || preview.isError || decision.isError) {
    return (
      <ErrorState
        title={t('MCP authorization expired or could not be verified.')}
      />
    )
  }
  if (!preview.data) return <LoadingState />
  const app = preview.data
  return (
    <ConfirmDialog
      open
      title={t('Authorize MCP connection')}
      desc={
        <div className='flex flex-col gap-3 wrap-anywhere'>
          <p>
            {t('{{app}} wants to connect {{server}} to your account.', {
              app: app.app_id,
              server: app.name,
              interpolation: { escapeValue: false },
            })}
          </p>
          <p>
            <bdi>{user?.username}</bdi>
          </p>
          <p>
            {t('MCP server')}
            {' · '}
            <bdi>{app.host}</bdi>
          </p>
          <p>
            {t('Return to {{origin}} after authorization.', {
              origin: app.origin,
              interpolation: { escapeValue: false },
            })}
          </p>
          <p>
            {t('Apps using your API keys will be able to call this server.')}
          </p>
        </div>
      }
      isLoading={decision.isPending || decision.isSuccess}
      confirmText={t('Authorize')}
      onOpenChange={(open) => {
        if (!open && decision.isIdle) decision.mutate('cancel')
      }}
      handleConfirm={() => decision.mutate('confirm')}
    />
  )
}
