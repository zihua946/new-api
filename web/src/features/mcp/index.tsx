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
import { Suspense, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Main } from '@/components/layout/components/main'
import { LoadingState } from '@/components/loading-state'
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
import { MarketplacePage } from './marketplace-page'
import { AddServerMenu, ServerEditor, ServerPagination } from './server-actions'

interface MutationInput {
  method: 'POST' | 'PUT' | 'DELETE'
  path: string
  body: string
}

export function MCPPage(props: { admin: boolean }) {
  return props.admin ? <AdministrationMCPPage /> : <MarketplacePage />
}

function AdministrationMCPPage() {
  const { t } = useTranslation()
  const { status, loading } = useStatus()
  const user = useAuthStore((state) => state.auth.user)
  const canManage = hasPermission(user, 'mcp', 'sensitive_write')
  const verification = useSecureVerification()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('')
  const [page, setPage] = useState(1)
  const [editing, setEditing] = useState<string | null>(null)
  const [removing, setRemoving] = useState<MCPServer | null>(null)
  const enabled = status?.mcp_enabled === true
  const query = useQuery({
    queryKey: ['mcp', true, page, filter],
    queryFn: () => listServers(true, page, filter),
    enabled,
  })
  const mutation = useMutation({
    mutationFn: async (input: MutationInput) => {
      if (input.method !== 'PUT') {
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
      setRemoving(null)
      await queryClient.invalidateQueries({ queryKey: ['mcp'] })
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
          <h1 className='text-2xl font-semibold'>{t('MCP Management')}</h1>
          {enabled && canManage && (
            <AddServerMenu
              pending={pending}
              onManual={() => setEditing('new')}
              onImport={() => setEditing('import')}
            />
          )}
        </div>
        {loading && <LoadingState />}
        {!loading && !enabled && (
          <EmptyState title={t('MCP gateway is not enabled')} />
        )}
        {enabled && (
          <>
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
                      {server.enabled ? t('Enabled') : t('Disabled')}
                    </Badge>
                  </CardHeader>
                  <CardContent className='flex flex-col gap-3'>
                    <p className='text-muted-foreground text-sm'>
                      Streamable HTTP
                    </p>
                    <p className='text-sm break-all'>{server.url}</p>
                    <div className='flex min-w-0 items-center gap-2'>
                      <code className='min-w-0 flex-1 text-xs break-all'>
                        {server.gateway_url}
                      </code>
                      <CopyButton
                        value={server.gateway_url}
                        tooltip={t('Copy gateway URL')}
                      />
                    </div>
                    <div className='flex flex-wrap gap-2'>
                      <Button
                        variant='outline'
                        disabled={!canManage || pending}
                        onClick={() => setEditing(server.id)}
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
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>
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
              admin
              editing={editing}
              hidden={verification.isActive}
              pending={pending}
              onClose={() => setEditing(null)}
              onSubmit={perform}
            />
          )}
        </Suspense>
        <ConfirmDialog
          open={Boolean(removing)}
          onOpenChange={(open) => {
            if (!open && !pending) setRemoving(null)
          }}
          title={t('Delete MCP server')}
          desc={t('This server will become unavailable to all users.')}
          destructive
          isLoading={pending}
          handleConfirm={() => {
            if (removing) {
              void perform({
                method: 'DELETE',
                path: `/api/mcp/servers/${removing.id}`,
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
