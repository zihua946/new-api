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
  url.searchParams.set('code_challenge', challenge)
  url.searchParams.set('code_challenge_method', 'S256')
  signal.throwIfAborted()
  const frame = document.createElement('iframe')
  frame.hidden = true
  frame.src = url.href
  const code = await new Promise<string>((resolve, reject) => {
    signal.addEventListener('abort', () => reject(new Error()), { once: true })
    frame.addEventListener('load', () => {
      // Cross-origin documents (including the provider login page) are opaque.
      const href = frame.contentDocument?.URL
      if (!href) return
      const callback = new URL(href)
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
  }).finally(() => frame.remove())
  if (signal.aborted || useAuthStore.getState().auth.user) throw new Error()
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
  const [ready, setReady] = useState<string | null>()
  useEffect(() => {
    const parent = window.parent
    if (parent === window || parent !== window.top) {
      setReady(null)
      return
    }
    setReady(undefined)
    const controller = new AbortController()
    const { signal } = controller
    let proof = ''
    let nonce = ''
    let lastNonce = ''
    let received = false
    let timer = window.setTimeout(stop, 20000)
    const unsubscribe = useAuthStore.subscribe((state, previous) => {
      if (proof && state.auth.session?.sid !== previous.auth.session?.sid) {
        stop()
      }
    })
    function stop() {
      if (signal.aborted) return
      controller.abort()
      unsubscribe()
      window.clearTimeout(timer)
      setEmbedProof('')
      setReady(null)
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
      }
    }
    window.addEventListener('pagehide', stop, { signal })
    async function start() {
      const status = (await cache.fetchQuery(
        statusQueryOptions
      )) as SystemStatus
      const origins = status?.mcp_embed_origins ?? []
      if (signal.aborted || !status?.mcp_enabled || !origins.length) {
        return stop()
      }
      function challenge() {
        lastNonce = nonce
        received = false
        nonce = crypto.randomUUID()
        window.clearTimeout(timer)
        timer = window.setTimeout(stop, 20000)
        for (const origin of origins) {
          parent.postMessage({ type: 'mcp.ready', nonce }, origin)
        }
      }
      async function receive({ source, origin, data }: MessageEvent) {
        if (source !== parent || !origins.includes(origin)) return
        if (data?.type === 'mcp.logout') {
          if (data.nonce === nonce || (lastNonce && data.nonce === lastNonce)) {
            stop()
          }
          return
        }
        if (
          received ||
          data?.type !== 'mcp.ticket' ||
          data.nonce !== nonce ||
          typeof data.ticket !== 'string' ||
          data.ticket.length !== 43
        ) {
          return
        }
        const embed = { origin, nonce, ticket: data.ticket }
        received = true
        try {
          if (!proof && !useAuthStore.getState().auth.user) {
            await silentLogin(status, embed, signal)
          }
          const current = useAuthStore.getState().auth.session?.sid
          if (!current || signal.aborted) return stop()
          const res = await api.post('/api/mcp/embed/verify', embed, {
            signal,
            headers: {
              'X-MCP-Request': '1',
              ...(proof && { 'X-MCP-Embed': proof }),
            },
            singleUseAuthorization: true,
            skipErrorHandler: true,
          })
          const match = requireServerSuccess(res.data).data
          if (
            signal.aborted ||
            current !== useAuthStore.getState().auth.session?.sid ||
            !match?.proof ||
            !(match.expires_in > 60)
          ) {
            return stop()
          }
          proof = match.proof
          setEmbedProof(proof)
          lastNonce = ''
          setReady(current)
          // Keep drafts and pending authorization windows mounted on renewal.
          window.clearTimeout(timer)
          timer = window.setTimeout(challenge, (match.expires_in - 60) * 1000)
        } catch {
          stop()
        }
      }
      window.addEventListener('message', receive, { signal })
      challenge()
    }
    void start().catch(stop)
    return stop
  }, [cache])
  if (ready === null || (ready && ready !== sid)) {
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
    if (!sessionStorage.getItem('mcp:popup')) return
    sessionStorage.removeItem('mcp:popup')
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
