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
import {
  ChevronDown,
  FileJson,
  Pencil,
  Plus,
  RefreshCw,
  Search,
} from 'lucide-react'
import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Main } from '@/components/layout/components/main'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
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
import { ServerCard } from './server-card'

const ServerDialog = lazy(() =>
  import('./server-dialog').then((module) => ({ default: module.ServerDialog }))
)
const EditServerDialog = lazy(() =>
  import('./server-dialog').then((module) => ({
    default: module.EditServerDialog,
  }))
)
const ImportDialog = lazy(() =>
  import('./server-dialog').then((module) => ({ default: module.ImportDialog }))
)

interface MutationInput {
  method: 'POST' | 'PUT' | 'DELETE'
  path: string
  body?: string
  verify?: boolean
  connectID?: string
  connectSaved?: boolean
  checkID?: string
  enterMine?: boolean
}

export function MarketplacePage() {
  const { t, i18n } = useTranslation()
  const { status, loading } = useStatus()
  const userID = useAuthStore((state) => state.auth.user?.id)
  const navigate = useNavigate()
  const params = useSearch({ strict: false }) as {
    tab?: 'marketplace' | 'mine'
    oauth?: 'success' | 'failed'
    server?: string
  }
  const tab = params.tab ?? 'marketplace'
  const verification = useSecureVerification()
  const queryClient = useQueryClient()
  const [searchOpen, setSearchOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('')
  const [page, setPage] = useState(1)
  const [editing, setEditing] = useState<string | null>(null)
  const [importing, setImporting] = useState(false)
  const [confirming, setConfirming] = useState<{
    server: MCPServer
    reset: boolean
  } | null>(null)
  const [details, setDetails] = useState<string | null>(null)
  const checkedCallback = useRef<string | null>(null)
  const enabled = status?.mcp_enabled === true
  const query = useQuery({
    queryKey: ['mcp', 'catalog', userID, tab, page, filter],
    queryFn: () => listServers(false, page, filter, tab === 'mine'),
    enabled,
  })
  const mutation = useMutation({
    mutationFn: async (input: MutationInput) => {
      const body = input.body ?? '{}'
      let proof: string | undefined
      if (input.verify) {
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
      let result = await mutateServer(input.method, input.path, body, proof)
      setEditing(null)
      setImporting(false)
      setConfirming(null)
      if (input.enterMine) {
        setPage(1)
        await navigate({ to: '/mcp-marketplace', search: { tab: 'mine' } })
      }
      // Persisted membership is visible even if discovery or authorization fails next.
      await queryClient.invalidateQueries({ queryKey: ['mcp'] })
      let connectID = input.connectID
      if (input.connectSaved) {
        connectID =
          result.id ?? (result.ids?.length === 1 ? result.ids[0] : undefined)
      }
      if (connectID) {
        result = await mutateServer(
          'POST',
          `/api/mcp/connections/${connectID}`,
          '{}'
        )
      }
      if (result.authorization_url) {
        window.location.assign(result.authorization_url)
        return
      }
      const checkID = connectID ?? input.checkID
      if (checkID) {
        await mutateServer(
          'POST',
          `/api/mcp/connections/${checkID}/check`,
          '{}'
        )
      }
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['mcp'] }),
  })
  const perform = async (input: MutationInput) => {
    try {
      await mutation.mutateAsync(input)
    } catch (error) {
      handleServerError(error)
    }
  }
  const mutate = mutation.mutate
  useEffect(() => {
    if (
      enabled &&
      params.oauth === 'success' &&
      params.server &&
      checkedCallback.current !== params.server
    ) {
      checkedCallback.current = params.server
      mutate({
        method: 'POST',
        path: `/api/mcp/connections/${params.server}/check`,
      })
    }
  }, [enabled, params.oauth, params.server, mutate])
  const pending = mutation.isPending
  const servers = query.data?.items ?? []
  const personal = servers.filter((server) => server.source === 'personal')
  const market = servers.filter((server) => server.source !== 'personal')
  const detailServer = servers.find((server) => server.id === details)
  const renderServer = (server: MCPServer) => (
    <ServerCard
      key={server.id}
      server={server}
      market={tab === 'marketplace'}
      pending={pending}
      onAdd={() =>
        mutation.mutate({
          method: 'POST',
          path: `/api/mcp/subscriptions/${server.id}`,
          connectID: server.id,
          enterMine: true,
        })
      }
      onToggle={(value) =>
        mutation.mutate({
          method: value ? 'POST' : 'PUT',
          path: `/api/mcp/connections/${server.id}`,
          body: value ? '{}' : '{"enabled":false}',
          checkID: value ? server.id : undefined,
        })
      }
      onRemove={() => setConfirming({ server, reset: false })}
      onReset={() => setConfirming({ server, reset: true })}
      onEdit={() => setEditing(server.id)}
      onDetails={() => setDetails(server.id)}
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
              {tab === 'mine' && (
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        className='rounded-full px-5'
                        disabled={pending}
                      />
                    }
                  >
                    <Plus aria-hidden='true' />
                    {t('Add')}
                    <ChevronDown aria-hidden='true' />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align='end'>
                    <DropdownMenuGroup>
                      <DropdownMenuItem onClick={() => setEditing('new')}>
                        <Pencil aria-hidden='true' />
                        {t('Manually enter configuration')}
                      </DropdownMenuItem>
                      <DropdownMenuItem onClick={() => setImporting(true)}>
                        <FileJson aria-hidden='true' />
                        {t('Paste JSON configuration')}
                      </DropdownMenuItem>
                    </DropdownMenuGroup>
                  </DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          )}
        </div>
        {loading && <LoadingState />}
        {!loading && !enabled && (
          <EmptyState title={t('MCP gateway is not enabled')} />
        )}
        {enabled && (
          <>
            {params.oauth && (
              <Alert
                variant={params.oauth === 'failed' ? 'destructive' : 'default'}
              >
                <AlertDescription className='flex items-center justify-between gap-3'>
                  {params.oauth === 'success'
                    ? t('MCP authorization completed.')
                    : t(
                        'MCP authorization failed or expired. Please reconnect.'
                      )}
                  <Button
                    size='sm'
                    variant='ghost'
                    onClick={() =>
                      void navigate({ to: '/mcp-marketplace', search: { tab } })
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
                    search: { tab: value },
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
                    <div className='grid grid-cols-1 gap-x-6 gap-y-2 lg:grid-cols-2'>
                      {market.map(renderServer)}
                    </div>
                  </section>
                )}
              </TabsContent>
            </Tabs>
            {query.data && query.data.total > 50 && (
              <div className='flex justify-end gap-2'>
                <Button
                  variant='outline'
                  disabled={page <= 1 || query.isFetching}
                  onClick={() => setPage(page - 1)}
                >
                  {t('Previous')}
                </Button>
                <Button
                  variant='outline'
                  disabled={page * 50 >= query.data.total || query.isFetching}
                  onClick={() => setPage(page + 1)}
                >
                  {t('Next')}
                </Button>
              </div>
            )}
          </>
        )}
        <Suspense fallback={<LoadingState />}>
          {editing === 'new' && (
            <ServerDialog
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSave={(value) =>
                perform({
                  method: 'POST',
                  path: '/api/mcp/personal',
                  body: JSON.stringify(value),
                  verify: true,
                  connectSaved: true,
                  enterMine: true,
                })
              }
            />
          )}
          {editing && editing !== 'new' && (
            <EditServerDialog
              id={editing}
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSave={(value) =>
                perform({
                  method: 'PUT',
                  path: `/api/mcp/personal/${editing}`,
                  body: JSON.stringify(value),
                  verify: true,
                  connectSaved: true,
                  enterMine: true,
                })
              }
            />
          )}
          {importing && (
            <ImportDialog
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setImporting(false)}
              onImport={(body) =>
                perform({
                  method: 'POST',
                  path: '/api/mcp/personal/import',
                  body,
                  verify: true,
                  connectSaved: true,
                  enterMine: true,
                })
              }
            />
          )}
        </Suspense>
        {detailServer && (
          <ConnectionDetails
            server={detailServer}
            pending={pending}
            onClose={() => setDetails(null)}
            onCheck={() =>
              mutation.mutate({
                method: 'POST',
                path: `/api/mcp/connections/${detailServer.id}/check`,
              })
            }
            onAuthorize={() =>
              mutation.mutate({
                method: 'POST',
                path: `/api/mcp/connections/${detailServer.id}`,
                checkID: detailServer.id,
              })
            }
          />
        )}
        <ConfirmDialog
          open={Boolean(confirming) && !verification.isActive}
          onOpenChange={(open) => {
            if (!open && !pending) setConfirming(null)
          }}
          title={
            confirming?.reset
              ? t('Reset MCP connection')
              : t('Remove MCP server')
          }
          desc={
            confirming?.reset
              ? t(
                  'Reset clears OAuth authorization and reconnects this server. Your server configuration and headers are kept.'
                )
              : t(
                  'Remove this server from your list and delete your saved connection credentials?'
                )
          }
          destructive
          isLoading={pending}
          handleConfirm={() => {
            if (!confirming) return
            const server = confirming.server
            if (confirming.reset) {
              mutation.mutate({
                method: 'POST',
                path: `/api/mcp/connections/${server.id}/reset`,
                checkID: server.id,
              })
              return
            }
            const personal = server.source === 'personal'
            mutation.mutate({
              method: 'DELETE',
              path: `/api/mcp/${personal ? 'personal' : 'subscriptions'}/${server.id}`,
              body: JSON.stringify({ revision: server.revision }),
              verify: personal,
            })
          }}
        />
        <SecureVerificationDialog {...verification.dialogProps} />
      </div>
    </Main>
  )
}
