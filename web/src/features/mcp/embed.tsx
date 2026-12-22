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
import { CircleCheck, CircleX, Terminal } from 'lucide-react'
import { type ReactNode, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { Progress, ProgressLabel } from '@/components/ui/progress'
import type { SystemStatus } from '@/features/auth/types'
import { toIntlLocale } from '@/i18n/languages'
import { api, applyAuthBundle, isAuthBundle } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { buildOAuthAuthorizationUrl } from '@/lib/oauth'
import { requireServerSuccess } from '@/lib/server-error-message'
import { statusQueryOptions } from '@/lib/status-query'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'

import { setEmbedProof } from './api'
import { isAuthorizationWindow } from './authorization-window'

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

const closeDelay = 2000

export function PopupResult(props: { failed: boolean }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [popup] = useState(isAuthorizationWindow)
  const [remaining, setRemaining] = useState(popup ? closeDelay : 0)

  useEffect(() => {
    if (!popup) return
    try {
      sessionStorage.removeItem('mcp:popup')
    } catch {
      setRemaining(0)
      return
    }
    const deadline = performance.now() + closeDelay
    const tick = window.setInterval(() => {
      setRemaining(Math.max(0, deadline - performance.now()))
    }, 100)
    const close = window.setTimeout(() => {
      window.clearInterval(tick)
      setRemaining(0)
      window.close()
    }, closeDelay)
    return () => {
      window.clearInterval(tick)
      window.clearTimeout(close)
    }
  }, [popup])

  const Icon = props.failed ? CircleX : CircleCheck
  const color = props.failed ? 'text-destructive' : 'text-success'
  return (
    <main className='dark grid min-h-svh place-items-center bg-radial from-slate-800 to-slate-950 p-4 font-mono'>
      <section className='w-full max-w-xl min-w-0 overflow-hidden rounded-xl border border-slate-600 bg-gray-950 shadow-2xl'>
        <header className='relative flex items-center justify-center gap-2 border-b border-slate-700 bg-slate-800 py-3 text-xs text-slate-300'>
          <div aria-hidden='true' className='absolute left-4 flex gap-1.5'>
            <span className='bg-destructive size-2.5 rounded-full' />
            <span className='bg-warning size-2.5 rounded-full' />
            <span className='bg-success size-2.5 rounded-full' />
          </div>
          <Terminal aria-hidden='true' className='size-4' />
          MCP / OAuth
        </header>
        <div className='flex flex-col gap-9 px-6 py-10 sm:p-12'>
          <div
            role={props.failed ? 'alert' : 'status'}
            className={cn('flex items-start gap-3', color)}
          >
            <Icon aria-hidden='true' className='mt-0.5 size-6 shrink-0' />
            <h1 className='text-lg leading-7 font-semibold text-balance sm:text-xl'>
              {props.failed
                ? t('MCP authorization failed or expired. Please reconnect.')
                : t('MCP authorization completed.')}
            </h1>
          </div>
          {remaining > 0 ? (
            <Progress
              value={Math.round(((closeDelay - remaining) / closeDelay) * 100)}
              locale={locale}
              className={cn(
                'items-baseline [&_[data-slot=progress-indicator]]:bg-current [&_[data-slot=progress-indicator]]:duration-100 [&_[data-slot=progress-indicator]]:ease-linear motion-reduce:[&_[data-slot=progress-indicator]]:transition-none [&_[data-slot=progress-track]]:bg-slate-700',
                color
              )}
            >
              <ProgressLabel className='flex-1 text-slate-300'>
                {t('Closing this tab automatically')}
              </ProgressLabel>
              <span
                aria-hidden='true'
                className='text-sm text-slate-300 tabular-nums'
              >
                {t('{{value}}s', {
                  value: formatNumber(Math.ceil(remaining / 100) / 10, locale),
                })}
              </span>
            </Progress>
          ) : (
            <p className='text-sm text-slate-300'>
              {t('You can close this tab.')}
            </p>
          )}
        </div>
      </section>
    </main>
  )
}
