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
import { useQueryClient } from '@tanstack/react-query'
import { type ReactNode, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import type { SystemStatus } from '@/features/auth/types'
import { api, applyAuthBundle, isAuthBundle } from '@/lib/api'
import { buildOAuthAuthorizationUrl } from '@/lib/oauth'
import { requireServerSuccess } from '@/lib/server-error-message'
import { statusQueryOptions } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

import { setEmbedProof } from './api'

interface Match {
  origin: string
  nonce: string
  ticket: string
}

// Casdoor returns an inert document to a same-origin child. The host never
// receives the authorization code, state, cookies or resulting access token.
async function silentLogin(
  status: SystemStatus,
  embed: Match,
  signal: AbortSignal
) {
  const options = {
    signal,
    headers: { 'X-MCP-Request': '1' },
    skipAuthRefresh: true,
    skipErrorHandler: true,
  }
  const init = await api.post(
    '/api/oauth/state',
    { provider: 'casdoor', intent: 'login', embed },
    options
  )
  const { flow_token: state, challenge } = requireServerSuccess(init.data).data
  if (!state || !challenge) throw new Error()
  const url = new URL(
    buildOAuthAuthorizationUrl('casdoor', `mcp.${state}`, status)
  )
  if (url.protocol !== 'https:') throw new Error()
  url.searchParams.set('silentSignin', '1')
  url.searchParams.set('code_challenge', challenge)
  url.searchParams.set('code_challenge_method', 'S256')
  const frame = document.createElement('iframe')
  frame.hidden = true
  frame.src = url.href
  let timer: number
  const code = await new Promise<string>((resolve, reject) => {
    timer = window.setTimeout(() => reject(new Error()), 12000)
    signal.addEventListener('abort', () => reject(new Error()), { once: true })
    frame.addEventListener('load', () => {
      if (!frame.contentWindow) return
      let callback: URL
      try {
        callback = new URL(frame.contentWindow.location.href)
      } catch {
        return
      }
      if (
        callback.origin !== window.location.origin ||
        callback.pathname !== '/oauth/casdoor'
      ) {
        return
      }
      const params = callback.searchParams
      const code = params.get('code')
      if (
        params.get('state') !== `mcp.${state}` ||
        params.getAll('state').length !== 1 ||
        !code ||
        params.getAll('code').length !== 1 ||
        params.has('error')
      ) {
        reject(new Error())
      } else resolve(code)
    })
    document.body.append(frame)
  }).finally(() => {
    window.clearTimeout(timer)
    frame.remove()
  })
  if (useAuthStore.getState().auth.user) throw new Error()
  const response = await api.get('/api/oauth/casdoor', {
    ...options,
    disableDuplicate: true,
    params: { state, code },
  })
  const bundle = requireServerSuccess(response.data).data
  if (!isAuthBundle(bundle) || signal.aborted) throw new Error()
  applyAuthBundle(bundle)
}

export function EmbeddedMarket({ children }: { children: ReactNode }) {
  const { t } = useTranslation()
  const cache = useQueryClient()
  const sid = useAuthStore((s) => s.auth.session?.sid)
  const [ready, setReady] = useState<string>()
  const [failed, setFailed] = useState(false)
  const [attempt, retry] = useState(0)
  useEffect(() => {
    if (window.parent === window || window.parent !== window.top) {
      setFailed(true)
      return
    }
    let status: SystemStatus
    const abort = new AbortController()
    const nonce = crypto.randomUUID()
    let proof = ''
    const unsubscribe = useAuthStore.subscribe((state, previous) => {
      if (proof && state.auth.session?.sid !== previous.auth.session?.sid) {
        stop()
      }
    })
    let received = false
    let timer = window.setTimeout(stop, 20000)
    function stop() {
      if (abort.signal.aborted) return
      abort.abort()
      unsubscribe()
      window.clearTimeout(timer)
      setEmbedProof('')
      setReady(undefined)
      setFailed(true)
      cache.removeQueries({ queryKey: ['mcp'] })
      const token = useAuthStore.getState().auth.accessToken
      if (proof && token) {
        void fetch('/api/mcp/embed', {
          method: 'DELETE',
          keepalive: true,
          headers: {
            Authorization: `Bearer ${token}`,
            'X-MCP-Request': '1',
            'X-MCP-Embed': proof,
          },
        }).catch(() => {})
        proof = ''
      }
    }
    async function receive(event: MessageEvent) {
      if (
        abort.signal.aborted ||
        event.source !== window.parent ||
        !status.mcp_embed_origins?.includes(event.origin) ||
        event.data?.nonce !== nonce
      ) {
        return
      }
      if (event.data.type === 'mcp.logout') {
        stop()
        return
      }
      if (
        received ||
        event.data.type !== 'mcp.ticket' ||
        typeof event.data.ticket !== 'string' ||
        event.data.ticket.length !== 43
      ) {
        return
      }
      received = true
      const embed = { origin: event.origin, nonce, ticket: event.data.ticket }
      try {
        if (!useAuthStore.getState().auth.user) {
          await silentLogin(status, embed, abort.signal)
        }
        const current = useAuthStore.getState().auth.session?.sid
        const res = await api.post('/api/mcp/embed/verify', embed, {
          signal: abort.signal,
          headers: { 'X-MCP-Request': '1' },
          singleUseAuthorization: true,
          skipErrorHandler: true,
        })
        const match = requireServerSuccess(res.data).data
        if (abort.signal.aborted) return
        if (
          !current ||
          current !== useAuthStore.getState().auth.session?.sid ||
          !match?.proof
        ) {
          throw new Error()
        }
        proof = match.proof
        setEmbedProof(proof)
        window.clearTimeout(timer)
        timer = window.setTimeout(
          () => retry((v) => v + 1),
          match.expires_in * 1000
        )
        setReady(current)
      } catch {
        if (!abort.signal.aborted) stop()
      }
    }
    setFailed(false)
    // Login clears the session cache. Keep a single handshake per load,
    // independent of subsequent status refetches.
    const { signal } = abort
    window.addEventListener('pagehide', stop, { signal })
    void cache
      .fetchQuery(statusQueryOptions)
      .then((data) => {
        if (signal.aborted) return
        status = data as SystemStatus
        const origins = status?.mcp_embed_origins
        if (!status?.mcp_enabled || !origins?.length) return stop()
        window.addEventListener('message', receive, { signal })
        for (const origin of origins) {
          window.parent.postMessage({ type: 'mcp.ready', nonce }, origin)
        }
      })
      .catch(stop)
    return stop
  }, [attempt, cache])
  if (failed || (ready && ready !== sid)) {
    return (
      <ErrorState
        title={t('MCP authorization expired or could not be verified.')}
        onRetry={() => window.location.reload()}
        action={
          <Button
            onClick={() =>
              window.open('/sign-in', '_blank', 'noopener,noreferrer')
            }
          >
            {t('Sign in')}
          </Button>
        }
      />
    )
  }
  if (!ready) return <LoadingState />
  return children
}

export function PopupResult({ failed }: { failed: boolean }) {
  const { t } = useTranslation()
  useEffect(() => {
    const id = sessionStorage.getItem('mcp:popup')
    if (!id) return
    sessionStorage.removeItem('mcp:popup')
    if (typeof BroadcastChannel !== 'undefined') {
      const channel = new BroadcastChannel(`mcp:${id}`)
      channel.postMessage('complete')
      channel.close()
    }
    window.close()
  }, [])
  return (
    <ErrorState
      title={
        failed
          ? t('MCP authorization failed or expired. Please reconnect.')
          : t('MCP authorization completed.')
      }
    />
  )
}
