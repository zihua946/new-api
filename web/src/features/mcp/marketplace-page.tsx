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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useSearch } from '@tanstack/react-router'
import { RefreshCw, Search } from 'lucide-react'
import { Suspense, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Main } from '@/components/layout/components/main'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { watchOAuthPopupClosed } from '@/features/auth/lib/oauth-bind-window'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  listServers,
  mutateServer,
  mutationDigest,
  type MCPServer,
} from './api'
import { ConnectionDetails } from './connection-details'
import { EmbeddedMarket, PopupResult } from './embed'
import { AddServerMenu, ServerEditor, ServerPagination } from './server-actions'
import { ServerCard } from './server-card'

interface MutationInput {
  method: 'POST' | 'PUT' | 'DELETE'
  path: string
  body?: string
  enterMine?: boolean
}

export function MarketplacePage() {
  const { embed, popup } = useSearch({ strict: false })
  if (popup && window.self === window.top) {
    return <PopupResult failed={popup === 'failed'} />
  }
  if (embed || window.top !== window.self) {
    return (
      <EmbeddedMarket>
        <MarketplaceCatalog embedded />
      </EmbeddedMarket>
    )
  }
  return <MarketplaceCatalog />
}

function MarketplaceCatalog({ embedded = false }: { embedded?: boolean }) {
  const { t, i18n } = useTranslation()
  const { status, loading } = useStatus()
  const userID = useAuthStore((state) => state.auth.user?.id)
  const navigate = useNavigate()
  const params = useSearch({ strict: false }) as {
    tab?: 'marketplace' | 'mine'
    oauth?: 'success' | 'failed'
  }
  const tab = params.tab ?? 'marketplace'
  const verification = useSecureVerification()
  const queryClient = useQueryClient()
  const [searchOpen, setSearchOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('')
  const [page, setPage] = useState(1)
  const [editing, setEditing] = useState<string | null>(null)
  const [confirming, setConfirming] = useState<{
    server: MCPServer
    action: 'remove' | 'deleteAuthorization'
  } | null>(null)
  const [details, setDetails] = useState<string | null>(null)
  const enabled = status?.mcp_enabled === true
  const query = useQuery({
    queryKey: ['mcp', 'catalog', userID, tab, page, filter],
    queryFn: () => listServers(false, page, filter, tab === 'mine'),
    enabled,
  })
  const popup = useAuthorizationWindow(userID)
  const embed = embedded ? true : undefined
  const mutation = useMutation({
    mutationFn: async (input: MutationInput) => {
      const body = input.body ?? '{}'
      let proof: string | undefined
      if (
        input.method === 'PUT' &&
        input.path.startsWith('/api/mcp/personal/')
      ) {
        const verified = await verification.requestVerification({
          scope: 'mcp.connect',
          context: {
            target: `${input.method} ${input.path}`,
            digest: await mutationDigest(body),
          },
        })
        if (!verified) return
        proof = verified.proof_token
      }
      const connectSaved =
        input.method === 'POST' && input.path.startsWith('/api/mcp/personal')
      const mayAuthorize =
        connectSaved ||
        (input.method === 'POST' &&
          /^\/api\/mcp\/connections\/[^/]+$/.test(input.path))
      const reserved =
        embedded && mayAuthorize ? window.open('', '_blank') : null
      let enterMine = input.enterMine
      let redirect: string | undefined
      try {
        let result = await mutateServer(input.method, input.path, body, proof)
        setEditing(null)
        setConfirming(null)
        if (connectSaved) {
          enterMine = true
          const id =
            result.id ?? (result.ids?.length === 1 ? result.ids[0] : undefined)
          if (id) {
            result = await mutateServer(
              'POST',
              `/api/mcp/connections/${id}`,
              '{}'
            )
          }
        }
        redirect = result.authorization_url
      } finally {
        if (!redirect) reserved?.close()
        // Discovery can fail after saving the membership. Refresh only the
        // destination page, and let the callback load it after an OAuth redirect.
        const changePage = enterMine && (tab !== 'mine' || page !== 1)
        await queryClient.invalidateQueries({
          queryKey: ['mcp', 'catalog', userID],
          refetchType: redirect || changePage ? 'none' : 'active',
        })
        if (changePage && (!redirect || embedded)) {
          setPage(1)
          if (tab !== 'mine') {
            await navigate({
              to: '/mcp-marketplace',
              search: { tab: 'mine', embed },
            })
          }
        }
      }
      if (redirect) {
        if (embedded) popup.start(redirect, reserved)
        else window.location.assign(redirect)
      }
    },
  })
  const perform = async (input: MutationInput) => {
    try {
      await mutation.mutateAsync(input)
    } catch (error) {
      handleServerError(error)
    }
  }
  const pending = mutation.isPending || popup.pending
  let oauthMessage: string | undefined
  if (!embedded && params.oauth === 'success') {
    oauthMessage = t('MCP authorization completed.')
  } else if (!embedded && params.oauth === 'failed') {
    oauthMessage = t('MCP authorization failed or expired. Please reconnect.')
  }
  const servers = query.data?.items ?? []
  const personal = servers.filter((server) => server.source === 'personal')
  const market = servers.filter((server) => server.source !== 'personal')
  const detailServer = servers.find((server) => server.id === details)
  const checkPath = `/api/mcp/connections/${details}/check`
  const renderServer = (server: MCPServer) => (
    <ServerCard
      key={server.id}
      server={server}
      market={tab === 'marketplace'}
      pending={pending}
      onAdd={() =>
        mutation.mutate({
          method: 'POST',
          path: `/api/mcp/connections/${server.id}`,
          enterMine: true,
        })
      }
      onToggle={(enabled) => {
        if (enabled && server.status === 'reauthorize') {
          setDetails(server.id)
          return
        }
        const connect = enabled && server.status !== 'paused'
        mutation.mutate({
          method: connect ? 'POST' : 'PUT',
          path: `/api/mcp/connections/${server.id}`,
          body: connect ? undefined : JSON.stringify({ enabled }),
        })
      }}
      onRemove={() => setConfirming({ server, action: 'remove' })}
      onEdit={() => setEditing(server.id)}
      onDetails={() => {
        // A previous check may have finished while the dialog was closed.
        if (!pending) mutation.reset()
        setDetails(server.id)
      }}
    />
  )
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return (
    <Main>
      <div className='flex min-h-0 flex-1 flex-col gap-8 overflow-y-auto p-4 sm:p-8'>
        <div className='flex flex-wrap items-center justify-between gap-4'>
          <div>
            <h1 className='text-2xl font-semibold'>{t('MCP Marketplace')}</h1>
            <p className='text-muted-foreground mt-2 text-sm'>
              {t(
                'Connect external apps and services to simplify your workflow.'
              )}
            </p>
          </div>
          {enabled && (
            <div className='flex items-center gap-2'>
              <Button
                variant='ghost'
                size='icon'
                aria-label={t('Refresh MCP servers')}
                disabled={pending || query.isFetching}
                onClick={() => void query.refetch()}
              >
                <RefreshCw aria-hidden='true' />
              </Button>
              <Button
                variant='ghost'
                size='icon'
                aria-label={t('Search MCP servers')}
                aria-expanded={searchOpen}
                onClick={() => setSearchOpen(!searchOpen)}
              >
                <Search aria-hidden='true' />
              </Button>
              <AddServerMenu
                pending={pending}
                onManual={() => setEditing('new')}
                onImport={() => setEditing('import')}
              />
            </div>
          )}
        </div>
        {popup.fallback}
        {loading && <LoadingState />}
        {!loading && !enabled && (
          <EmptyState title={t('MCP gateway is not enabled')} />
        )}
        {enabled && (
          <>
            {oauthMessage && (
              <Alert
                variant={params.oauth === 'failed' ? 'destructive' : 'default'}
              >
                <AlertDescription className='flex items-center justify-between gap-3'>
                  {oauthMessage}
                  <Button
                    size='sm'
                    variant='ghost'
                    onClick={() =>
                      void navigate({
                        to: '/mcp-marketplace',
                        search: { tab, embed },
                      })
                    }
                  >
                    {t('Dismiss')}
                  </Button>
                </AlertDescription>
              </Alert>
            )}
            <Tabs
              value={tab}
              onValueChange={(value) => {
                if (value === 'mine' || value === 'marketplace') {
                  setPage(1)
                  void navigate({
                    to: '/mcp-marketplace',
                    search: { tab: value, embed },
                  })
                }
              }}
            >
              <TabsList variant='line' className='mb-6 gap-5'>
                <TabsTrigger value='marketplace'>{t('Market')}</TabsTrigger>
                <TabsTrigger value='mine'>
                  {t('My MCP servers')}{' '}
                  {formatNumber(query.data?.mine_total ?? 0, locale)}
                </TabsTrigger>
              </TabsList>
              {searchOpen && (
                <form
                  className='mb-4 flex gap-2'
                  onSubmit={(event) => {
                    event.preventDefault()
                    setFilter(search)
                    setPage(1)
                  }}
                >
                  <Input
                    aria-label={t('Search MCP servers')}
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                    autoFocus
                  />
                  <Button type='submit' variant='outline'>
                    {t('Search')}
                  </Button>
                </form>
              )}
              {query.isPending && <LoadingState />}
              {query.isError && (
                <ErrorState onRetry={() => void query.refetch()} />
              )}
              {query.data && servers.length === 0 && (
                <EmptyState
                  title={
                    tab === 'mine'
                      ? t('No MCP servers added yet')
                      : t('No MCP servers found')
                  }
                />
              )}
              <TabsContent value='marketplace'>
                <div className='grid grid-cols-1 gap-x-6 gap-y-2 lg:grid-cols-2'>
                  {market.map(renderServer)}
                </div>
              </TabsContent>
              <TabsContent value='mine' className='flex flex-col gap-10'>
                {personal.length > 0 && (
                  <section aria-label={t('Custom')}>
                    <h2 className='text-muted-foreground mb-3 text-sm'>
                      {t('Custom')}
                    </h2>
                    <div className='flex flex-col gap-2'>
                      {personal.map(renderServer)}
                    </div>
                  </section>
                )}
                {market.length > 0 && (
                  <section aria-label={t('Market')}>
                    <h2 className='text-muted-foreground mb-3 text-sm'>
                      {t('Market')}
                    </h2>
                    <div className='flex flex-col gap-2'>
                      {market.map(renderServer)}
                    </div>
                  </section>
                )}
              </TabsContent>
            </Tabs>
            <ServerPagination
              page={page}
              total={query.data?.total}
              pending={query.isFetching}
              onPage={setPage}
            />
          </>
        )}
        <Suspense fallback={<LoadingState />}>
          {editing && (
            <ServerEditor
              editing={editing}
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSubmit={perform}
            />
          )}
        </Suspense>
        {detailServer && (
          <ConnectionDetails
            server={detailServer}
            pending={pending}
            onDeleteAuthorization={
              tab === 'mine'
                ? () =>
                    setConfirming({
                      server: detailServer,
                      action: 'deleteAuthorization',
                    })
                : undefined
            }
            checkStatus={
              mutation.variables?.path === checkPath
                ? mutation.status
                : undefined
            }
            onCheck={() => mutation.mutate({ method: 'POST', path: checkPath })}
            onClose={() => setDetails(null)}
          />
        )}
        <ConfirmDialog
          open={Boolean(confirming) && !verification.isActive}
          onOpenChange={(open) => {
            if (!open && !pending) setConfirming(null)
          }}
          title={
            confirming?.action === 'deleteAuthorization'
              ? t('Delete MCP authorization')
              : t('Remove MCP server')
          }
          desc={
            confirming?.action === 'deleteAuthorization'
              ? t(
                  'Delete your saved OAuth tokens for {{name}}? All apps using this connection will lose access. The server and its headers will be kept.',
                  { name: confirming.server.name }
                )
              : t(
                  'Remove this server from your list and delete your saved connection credentials?'
                )
          }
          confirmText={
            confirming?.action === 'deleteAuthorization'
              ? t('Delete')
              : undefined
          }
          destructive
          isLoading={pending}
          handleConfirm={() => {
            if (!confirming) return
            const server = confirming.server
            if (confirming.action === 'deleteAuthorization') {
              mutation.mutate({
                method: 'DELETE',
                path: `/api/mcp/connections/${server.id}`,
              })
              return
            }
            const personal = server.source === 'personal'
            mutation.mutate({
              method: 'DELETE',
              path: `/api/mcp/${personal ? 'personal' : 'subscriptions'}/${server.id}`,
              body: JSON.stringify({ revision: server.revision }),
            })
          }}
        />
        <SecureVerificationDialog {...verification.dialogProps} />
      </div>
    </Main>
  )
}

// The callback is already processed by the gateway. Only signal completion
// across same-origin windows, then read the authoritative connection state.
function useAuthorizationWindow(userID?: number) {
  const { t } = useTranslation()
  const cache = useQueryClient()
  const [url, setBlockedURL] = useState('')
  const [pending, setPending] = useState(false)
  const cleanup = useRef<() => void>(() => {})
  useEffect(() => () => cleanup.current(), [])
  function start(target: string, popup: Window | null) {
    if (!popup || popup.closed) {
      setBlockedURL(target)
      return
    }
    setBlockedURL('')
    cleanup.current()
    const name = crypto.randomUUID()
    popup.sessionStorage.setItem('mcp:popup', name)
    const channel =
      typeof BroadcastChannel !== 'undefined'
        ? new BroadcastChannel(`mcp:${name}`)
        : null
    const stop = watchOAuthPopupClosed(popup, finish)
    const timeout = window.setTimeout(finish, 600000)
    function finish() {
      cleanup.current()
      setPending(false)
      void cache.invalidateQueries({ queryKey: ['mcp', 'catalog', userID] })
    }
    cleanup.current = () => {
      cleanup.current = () => {}
      stop()
      window.clearTimeout(timeout)
      channel?.close()
      if (!popup.closed) popup.close()
    }
    channel?.addEventListener('message', finish)
    setPending(true)
    popup.opener = null
    popup.location.replace(target)
  }
  const fallback = url ? (
    <ErrorState
      title={t('OAuth pop-up was blocked')}
      action={
        <Button onClick={() => start(url, window.open('', '_blank'))}>
          {t('Authorize')}
        </Button>
      }
    />
  ) : null
  return { pending, start, fallback }
}
