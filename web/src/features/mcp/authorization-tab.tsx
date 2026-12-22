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
import { useQuery } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import type { SystemStatus } from '@/features/auth/types'
import { statusQueryOptions } from '@/lib/status-query'

import { mutateServer } from './api'

export function redirectToAuthorization(tab: Window, target: string) {
  tab.opener = null
  try {
    tab.sessionStorage.setItem('mcp:popup', '1')
  } catch {
    // The result page will offer manual closing if storage is disabled.
  }
  tab.location.replace(target)
}

export function AuthorizationTab(props: { origin?: string }) {
  const { t } = useTranslation()
  const { data, isPending } = useQuery(statusQueryOptions)
  const [failed, setFailed] = useState(false)
  const origin = props.origin
  const allowed =
    !!origin &&
    (data as SystemStatus | undefined)?.mcp_bff_origins?.includes(origin)

  useEffect(() => {
    if (!allowed || !origin) return
    const host = window.opener as Window | null
    if (!host || host.closed) {
      setFailed(true)
      return
    }
    const controller = new AbortController()
    const timeout = window.setTimeout(() => {
      controller.abort()
      setFailed(true)
    }, 90000)

    async function receive(event: MessageEvent) {
      if (
        event.source !== host ||
        event.origin !== origin ||
        event.data?.type !== 'mcp.authorize' ||
        typeof event.data.ticket !== 'string' ||
        !/^[\w-]{43}$/.test(event.data.ticket)
      )
        return
      window.removeEventListener('message', receive)
      window.clearTimeout(timeout)
      window.opener = null
      try {
        const result = await mutateServer(
          'POST',
          '/api/mcp/oauth/launch',
          JSON.stringify({ origin, ticket: event.data.ticket })
        )
        if (controller.signal.aborted) return
        if (!result.authorization_url) throw new Error()
        redirectToAuthorization(window, result.authorization_url)
      } catch {
        if (!controller.signal.aborted) setFailed(true)
      }
    }

    window.addEventListener('message', receive, { signal: controller.signal })
    host.postMessage({ type: 'mcp.authorize.ready' }, origin)
    return () => {
      controller.abort()
      window.clearTimeout(timeout)
    }
  }, [allowed, origin])

  if (failed || (!isPending && !allowed)) {
    return (
      <ErrorState
        title={t('MCP authorization expired or could not be verified.')}
      />
    )
  }
  return <LoadingState className='min-h-svh' />
}
