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
import { lazy, Suspense, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Main } from '@/components/layout/components/main'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { useStatus } from '@/hooks/use-status'
import { hasPermission } from '@/lib/admin-permissions'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  listServers,
  mutateServer,
  mutationDigest,
  type MCPServer,
} from './api'
import { MCPConnectionControls } from './connection-controls'
import { MarketplacePage } from './marketplace-page'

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
  body: string
}

export function MCPPage(props: { admin: boolean }) {
  return props.admin ? <AdministrationMCPPage admin /> : <MarketplacePage />
}

function AdministrationMCPPage(props: { admin: boolean }) {
  const { t } = useTranslation()
  const { status, loading } = useStatus()
  const navigate = useNavigate()
  const searchParams = useSearch({ strict: false }) as {
    oauth?: 'success' | 'failed'
  }
  const user = useAuthStore((state) => state.auth.user)
  const canManage = hasPermission(user, 'mcp', 'sensitive_write')
  const verification = useSecureVerification()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('')
  const [page, setPage] = useState(1)
  const [editing, setEditing] = useState<MCPServer | 'new' | null>(null)
  const [importing, setImporting] = useState(false)
  const [removing, setRemoving] = useState<MCPServer | null>(null)
  const enabled = status?.mcp_enabled === true
  const query = useQuery({
    queryKey: ['mcp', props.admin, page, filter],
    queryFn: () => listServers(props.admin, page, filter),
    enabled,
  })
  const mutation = useMutation({
    mutationFn: async (input: MutationInput) => {
      if (!props.admin) {
        return mutateServer(input.method, input.path, input.body)
      }
      const digest = await mutationDigest(input.body)
      const proof = await verification.requestVerification({
        scope: 'mcp.manage',
        context: { target: `${input.method} ${input.path}`, digest },
      })
      if (!proof) return null
      return mutateServer(
        input.method,
        input.path,
        input.body,
        proof.proof_token
      )
    },
    onSuccess: async (result) => {
      if (result === null) return
      setEditing(null)
      setImporting(false)
      setRemoving(null)
      await queryClient.invalidateQueries({ queryKey: ['mcp'] })
      if (result.authorization_url) {
        window.location.assign(result.authorization_url)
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
  const pending = mutation.isPending

  return (
    <Main>
      <div className='flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-4 sm:p-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <h1 className='text-2xl font-semibold'>
            {props.admin ? t('MCP Management') : t('MCP Marketplace')}
          </h1>
          {props.admin && enabled && canManage && (
            <div className='flex gap-2'>
              <Button
                variant='outline'
                disabled={pending}
                onClick={() => setImporting(true)}
              >
                {t('Import JSON')}
              </Button>
              <Button disabled={pending} onClick={() => setEditing('new')}>
                {t('Add MCP server')}
              </Button>
            </div>
          )}
        </div>
        {loading && <LoadingState />}
        {!loading && !enabled && (
          <EmptyState title={t('MCP gateway is not enabled')} />
        )}
        {enabled && (
          <>
            {!props.admin && (
              <p className='text-muted-foreground text-sm'>
                {t(
                  'Connect a server, then use its gateway URL with your platform API key. All your active API keys can access your connected servers.'
                )}
              </p>
            )}
            {!props.admin && searchParams.oauth && (
              <Alert
                variant={
                  searchParams.oauth === 'failed' ? 'destructive' : 'default'
                }
              >
                <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
                  {searchParams.oauth === 'success'
                    ? t('MCP authorization completed.')
                    : t(
                        'MCP authorization failed or expired. Please reconnect.'
                      )}
                  <Button
                    size='sm'
                    variant='ghost'
                    onClick={() =>
                      void navigate({ to: '/mcp-marketplace', search: {} })
                    }
                  >
                    {t('Dismiss')}
                  </Button>
                </AlertDescription>
              </Alert>
            )}
            <form
              className='flex gap-2'
              onSubmit={(event) => {
                event.preventDefault()
                setFilter(search)
                setPage(1)
              }}
            >
              <Input
                aria-label={t('Search MCP servers')}
                placeholder={t('Search MCP servers')}
                value={search}
                onChange={(event) => setSearch(event.target.value)}
              />
              <Button type='submit' variant='outline'>
                {t('Search')}
              </Button>
            </form>
            {query.isLoading && <LoadingState />}
            {query.isError && (
              <ErrorState onRetry={() => void query.refetch()} />
            )}
            {query.data?.items.length === 0 && (
              <EmptyState title={t('No MCP servers found')} />
            )}
            <div className='grid grid-cols-1 gap-4 lg:grid-cols-2'>
              {query.data?.items.map((server) => (
                <Card key={server.id} className='min-w-0'>
                  <CardHeader className='flex flex-row items-start justify-between gap-2'>
                    <CardTitle className='min-w-0 break-words'>
                      {server.name}
                    </CardTitle>
                    <Badge variant='secondary' className='shrink-0'>
                      {props.admin &&
                        (server.enabled ? t('Enabled') : t('Disabled'))}
                      {!props.admin &&
                        server.status === 'connected' &&
                        t('Connected')}
                      {!props.admin &&
                        server.status === 'paused' &&
                        t('Disabled')}
                      {!props.admin &&
                        server.status !== 'connected' &&
                        server.status !== 'paused' &&
                        t('Not connected')}
                    </Badge>
                  </CardHeader>
                  <CardContent className='flex flex-col gap-3'>
                    <p className='text-muted-foreground text-sm'>
                      Streamable HTTP
                    </p>
                    {props.admin && (
                      <p className='text-sm break-all'>{server.url}</p>
                    )}
                    <div className='flex min-w-0 items-center gap-2'>
                      <code className='min-w-0 flex-1 text-xs break-all'>
                        {server.gateway_url}
                      </code>
                      <CopyButton
                        value={server.gateway_url}
                        tooltip={t('Copy gateway URL')}
                      />
                    </div>
                    {server.status === 'reauthorize' && (
                      <p className='text-destructive text-sm'>
                        {t('Authorize this MCP server again.')}
                      </p>
                    )}
                    <div className='flex flex-wrap gap-2'>
                      {props.admin ? (
                        <>
                          <Button
                            variant='outline'
                            disabled={!canManage || pending}
                            onClick={() => setEditing(server)}
                          >
                            {t('Edit')}
                          </Button>
                          <Button
                            variant='destructive'
                            disabled={!canManage || pending}
                            onClick={() => setRemoving(server)}
                          >
                            {t('Delete')}
                          </Button>
                        </>
                      ) : (
                        <>
                          <MCPConnectionControls
                            server={server}
                            pending={pending}
                            onToggle={(checked) =>
                              void perform({
                                method: checked ? 'POST' : 'PUT',
                                path: `/api/mcp/connections/${server.id}`,
                                body: checked
                                  ? '{}'
                                  : JSON.stringify({ enabled: false }),
                              })
                            }
                            onReset={() => setRemoving(server)}
                          />
                          <CopyButton
                            variant='outline'
                            size='default'
                            value={JSON.stringify(
                              {
                                mcpServers: {
                                  [server.name]: {
                                    type: 'streamable-http',
                                    url: server.gateway_url,
                                    headers: {
                                      Authorization: 'Bearer YOUR_API_KEY',
                                    },
                                  },
                                },
                              },
                              null,
                              2
                            )}
                          >
                            {t('Copy configuration')}
                          </CopyButton>
                        </>
                      )}
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>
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
              admin
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSave={(value) =>
                perform({
                  method: 'POST',
                  path: '/api/mcp/servers',
                  body: JSON.stringify(value),
                })
              }
            />
          )}
          {editing && editing !== 'new' && (
            <EditServerDialog
              admin
              id={editing.id}
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSave={(value) =>
                perform({
                  method: 'PUT',
                  path: `/api/mcp/servers/${editing.id}`,
                  body: JSON.stringify(value),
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
                  path: '/api/mcp/servers/import',
                  body,
                })
              }
            />
          )}
        </Suspense>
        <ConfirmDialog
          open={Boolean(removing) && !verification.isActive}
          onOpenChange={(open) => {
            if (!open && !pending) setRemoving(null)
          }}
          title={
            props.admin ? t('Delete MCP server') : t('Reset MCP connection')
          }
          desc={
            props.admin
              ? t('This server will become unavailable to all users.')
              : t(
                  'Reset removes your saved MCP credentials. You will need to authorize this server again.'
                )
          }
          destructive
          isLoading={pending}
          handleConfirm={() => {
            if (removing) {
              void perform({
                method: 'DELETE',
                path: `/api/mcp/${props.admin ? 'servers' : 'connections'}/${removing.id}`,
                body: JSON.stringify({ revision: removing.revision }),
              })
            }
          }}
        />
        <SecureVerificationDialog {...verification.dialogProps} />
      </div>
    </Main>
  )
}
