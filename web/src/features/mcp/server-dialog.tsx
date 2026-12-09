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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { ClipboardPaste } from 'lucide-react'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { JsonCodeEditor } from '@/components/json-code-editor'
import { JsonEditor } from '@/components/json-editor'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import { serverDetails, type MCPServer } from './api'
import {
  importServerNames,
  parseHeaders,
  serverSchema,
  type ServerFormValues,
} from './schema'

interface ServerDialogProps {
  server?: MCPServer
  admin?: boolean
  hidden: boolean
  pending: boolean
  onClose: () => void
  onSave: (value: object) => Promise<void>
}

export function EditServerDialog(
  props: Omit<ServerDialogProps, 'server'> & { id: string }
) {
  const { t } = useTranslation()
  const userID = useAuthStore((state) => state.auth.user?.id)
  const query = useQuery({
    queryKey: ['mcp', 'details', userID, props.admin, props.id],
    queryFn: () => serverDetails(props.id, props.admin === true),
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  if (query.isPending || query.isFetching || query.isError) {
    return (
      <Dialog
        open={!props.hidden}
        onOpenChange={(open) => {
          if (!open) props.onClose()
        }}
        title={t('Edit MCP server')}
      >
        {query.isPending || query.isFetching ? (
          <LoadingState />
        ) : (
          <ErrorState onRetry={() => void query.refetch()} />
        )}
      </Dialog>
    )
  }
  return <ServerDialog {...props} server={query.data} />
}

export function ServerDialog(props: ServerDialogProps) {
  const { t } = useTranslation()
  const [headersValid, setHeadersValid] = useState(true)
  const form = useForm<ServerFormValues>({
    resolver: zodResolver(serverSchema),
    defaultValues: {
      name: props.server?.name ?? '',
      description: props.server?.description ?? '',
      url: props.server?.url ?? '',
      timeout: props.server?.timeout ?? 60,
      enabled: props.server?.enabled ?? true,
      headers: '{}',
      replace_headers: !props.server?.has_headers,
    },
  })
  const values = form.watch()
  const errors = form.formState.errors
  const urlChanged = Boolean(
    props.server && values.url.trim() !== props.server.url
  )
  const preservingHeaders = props.server?.has_headers && !values.replace_headers
  let headers: Record<string, string> = {}
  try {
    headers = JSON.parse(values.headers) as Record<string, string>
  } catch {
    /* Validation is shown below. */
  }
  const preview = JSON.stringify(
    {
      mcpServers: {
        [values.name || 'my-mcp-server']: {
          type: 'http',
          url: values.url,
          ...(values.timeout !== 60 ? { timeout: values.timeout } : {}),
          ...(!preservingHeaders && Object.keys(headers).length
            ? { headers }
            : {}),
        },
      },
    },
    null,
    2
  )
  const submit = async (value: ServerFormValues) => {
    if (!headersValid) return
    await props.onSave({
      name: value.name,
      ...(props.admin ? { description: value.description } : {}),
      type: 'streamable-http',
      url: value.url,
      auth_mode: props.admin ? (props.server?.auth_mode ?? 'auto') : 'auto',
      timeout: value.timeout,
      enabled: props.admin ? value.enabled : true,
      revision: props.server?.revision,
      ...(value.replace_headers
        ? { headers: JSON.parse(value.headers) as Record<string, string> }
        : {}),
    })
  }
  const pasteHeaders = async () => {
    try {
      const pasted = parseHeaders(await navigator.clipboard.readText())
      form.setValue('headers', pasted, { shouldValidate: true })
      form.setValue('replace_headers', true)
    } catch (error) {
      handleServerError(
        error,
        t(
          'Unable to paste headers. Paste a JSON object or one Name: Value pair per line.'
        )
      )
    }
  }
  return (
    <Dialog
      open={!props.hidden}
      onOpenChange={(open) => {
        if (!open && !props.pending) props.onClose()
      }}
      title={props.server ? t('Edit MCP server') : t('Add MCP server')}
      description={
        props.server?.name ??
        t('Manually configure a new MCP server connection.')
      }
      contentClassName='sm:max-w-xl rounded-3xl'
      footerClassName='grid grid-cols-2'
      footer={
        <>
          <Button
            variant='secondary'
            className='rounded-full'
            disabled={props.pending}
            onClick={props.onClose}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='mcp-server'
            className='rounded-full'
            disabled={props.pending || !headersValid}
          >
            {props.server || props.admin ? t('Save') : t('Add')}
          </Button>
        </>
      }
    >
      <form id='mcp-server' onSubmit={form.handleSubmit(submit)}>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor='mcp-type'>{t('Server type')}</FieldLabel>
            <Select value='streamable-http' disabled={props.pending}>
              <SelectTrigger id='mcp-type' className='w-full rounded-full'>
                <SelectValue>Streamable HTTP</SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value='streamable-http'>
                    Streamable HTTP
                  </SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
          <Field data-invalid={Boolean(errors.name)}>
            <FieldLabel htmlFor='mcp-name'>
              {t('Server name')}{' '}
              <span aria-hidden='true' className='text-destructive'>
                *
              </span>
            </FieldLabel>
            <Input
              id='mcp-name'
              className='rounded-full'
              placeholder='my-mcp-server'
              aria-required='true'
              {...form.register('name')}
              aria-invalid={Boolean(errors.name)}
              disabled={props.pending}
            />
            {errors.name?.message && (
              <FieldDescription role='alert'>
                {t(errors.name.message)}
              </FieldDescription>
            )}
          </Field>
          {props.admin && (
            <Field data-invalid={Boolean(errors.description)}>
              <FieldLabel htmlFor='mcp-description'>
                {t('Description')}
              </FieldLabel>
              <Input
                id='mcp-description'
                {...form.register('description')}
                disabled={props.pending}
                aria-invalid={Boolean(errors.description)}
              />
              {errors.description?.message && (
                <FieldDescription role='alert'>
                  {t(errors.description.message)}
                </FieldDescription>
              )}
            </Field>
          )}
          <Field data-invalid={Boolean(errors.url)}>
            <FieldLabel htmlFor='mcp-url'>
              {t('Server URL')}{' '}
              <span aria-hidden='true' className='text-destructive'>
                *
              </span>
            </FieldLabel>
            <Input
              id='mcp-url'
              className='rounded-full'
              placeholder='https://example.com/mcp'
              aria-required='true'
              {...form.register('url')}
              aria-invalid={Boolean(errors.url)}
              disabled={props.pending}
            />
            {errors.url?.message && (
              <FieldDescription role='alert'>
                {t(errors.url.message)}
              </FieldDescription>
            )}
          </Field>
          <Field data-invalid={Boolean(errors.headers) || !headersValid}>
            <div className='flex items-center justify-between gap-2'>
              <FieldLabel>
                {t('Headers')}{' '}
                <span className='text-muted-foreground'>{t('(optional)')}</span>
              </FieldLabel>
              <Button
                type='button'
                size='sm'
                variant='ghost'
                disabled={props.pending}
                onClick={() => void pasteHeaders()}
              >
                <ClipboardPaste aria-hidden='true' />
                {t('Paste')}
              </Button>
            </div>
            {preservingHeaders ? (
              <>
                {(props.server?.header_names?.length
                  ? props.server.header_names
                  : ['Authorization']
                ).map((name) => (
                  <div key={name} className='grid grid-cols-2 gap-2'>
                    <Input
                      aria-label={t('Header name')}
                      value={name}
                      readOnly
                      className='rounded-full'
                    />
                    <Input
                      aria-label={t('Saved header value')}
                      value='••••••••'
                      readOnly
                      className='rounded-full'
                    />
                  </div>
                ))}
                <FieldDescription>
                  {urlChanged
                    ? t(
                        'Changing the server URL clears saved headers. Enter headers for the new address if needed.'
                      )
                    : t(
                        'Saved headers are configured. Leave them unchanged to keep their values.'
                      )}
                </FieldDescription>
                <div className='flex flex-wrap gap-2'>
                  <Button
                    type='button'
                    variant='ghost'
                    disabled={props.pending}
                    onClick={() => form.setValue('replace_headers', true)}
                  >
                    {t('Replace saved headers')}
                  </Button>
                  <Button
                    type='button'
                    variant='ghost'
                    disabled={props.pending}
                    onClick={() => {
                      form.setValue('headers', '{}')
                      form.setValue('replace_headers', true)
                    }}
                  >
                    {t('Clear saved headers')}
                  </Button>
                </div>
              </>
            ) : (
              <JsonEditor
                compact
                value={values.headers}
                onChange={(value) =>
                  form.setValue('headers', value || '{}', {
                    shouldValidate: true,
                  })
                }
                valueType='string'
                trimValues={false}
                caseInsensitiveKeys
                onValidityChange={setHeadersValid}
                keyLabel={t('Header name')}
                valueLabel={t('Header value')}
                keyPlaceholder='Authorization'
                valuePlaceholder='Bearer your-token'
                addLabel={t('Add Header')}
                disabled={props.pending}
              />
            )}
            {errors.headers?.message && (
              <FieldDescription role='alert'>
                {t(errors.headers.message)}
              </FieldDescription>
            )}
            {!headersValid && (
              <FieldDescription role='alert'>
                {t(
                  'Header names must be unique and cannot be empty when a value is entered.'
                )}
              </FieldDescription>
            )}
          </Field>
          <Field data-invalid={Boolean(errors.timeout)}>
            <FieldLabel htmlFor='mcp-timeout'>
              {t('Timeout (seconds)')}
            </FieldLabel>
            <FieldDescription>
              {t(
                'Timeout for connecting, listing tools and calling tools, in seconds (1–600). Leave blank to use 60 seconds.'
              )}
            </FieldDescription>
            <Input
              id='mcp-timeout'
              className='rounded-full'
              type='number'
              placeholder='60'
              min={1}
              max={600}
              {...form.register('timeout', {
                setValueAs: (value: string) =>
                  value === '' ? 60 : Number(value),
              })}
              aria-invalid={Boolean(errors.timeout)}
              disabled={props.pending}
            />
            {errors.timeout?.message && (
              <FieldDescription role='alert'>
                {t(errors.timeout.message)}
              </FieldDescription>
            )}
          </Field>
          {props.admin && (
            <Field orientation='horizontal'>
              <Checkbox
                id='mcp-enabled'
                checked={values.enabled}
                disabled={props.pending}
                onCheckedChange={(checked) =>
                  form.setValue('enabled', checked === true)
                }
              />
              <FieldLabel htmlFor='mcp-enabled'>
                {t('Publish in MCP marketplace')}
              </FieldLabel>
            </Field>
          )}
          {props.server && (
            <Field>
              <div className='flex items-center justify-between gap-2'>
                <FieldLabel>{t('JSON preview')}</FieldLabel>
                <CopyButton
                  value={preview}
                  size='sm'
                  aria-label={t('Copy configuration')}
                >
                  {t('Copy')}
                </CopyButton>
              </div>
              {preservingHeaders && (
                <FieldDescription>
                  {t(
                    'Saved secrets are omitted from this preview. Add your credentials before using the copied configuration.'
                  )}
                </FieldDescription>
              )}
              <pre
                aria-label={t('JSON preview')}
                className='bg-muted max-h-52 overflow-auto rounded-2xl p-4 text-xs break-all whitespace-pre-wrap'
              >
                {preview}
              </pre>
            </Field>
          )}
        </FieldGroup>
      </form>
    </Dialog>
  )
}

export function ImportDialog(
  props: Omit<ServerDialogProps, 'server' | 'onSave'> & {
    onImport: (json: string) => Promise<void>
  }
) {
  const { t } = useTranslation()
  const [json, setJson] = useState('')
  let names: string[] = []
  let valid = false
  try {
    names = importServerNames(json)
    valid = true
  } catch {
    /* Show validation below the editor. */
  }
  return (
    <Dialog
      open={!props.hidden}
      onOpenChange={(open) => {
        if (!open && !props.pending) props.onClose()
      }}
      title={t('Import MCP configuration')}
      description={t(
        'Paste an mcpServers JSON object. Only remote Streamable HTTP servers are supported.'
      )}
      footer={
        <>
          <Button
            variant='outline'
            disabled={props.pending}
            onClick={props.onClose}
          >
            {t('Cancel')}
          </Button>
          <Button
            disabled={!valid || props.pending}
            onClick={() => void props.onImport(json)}
          >
            {t('Import')}
          </Button>
        </>
      }
    >
      <FieldGroup>
        <Field>
          <JsonCodeEditor
            value={json}
            onChange={setJson}
            disabled={props.pending}
            ariaLabel={t('MCP JSON configuration')}
            placeholder='{"mcpServers":{"example":{"type":"streamable-http","url":"https://example.com/mcp"}}}'
          />
          {json && !valid && (
            <FieldDescription role='alert'>
              {t(
                'Provide 1 to 50 HTTP servers with valid URLs, optional headers and timeout. Local commands are not supported.'
              )}
            </FieldDescription>
          )}
          {valid && (
            <>
              <FieldLabel>{t('Servers to import')}</FieldLabel>
              <ul className='list-inside list-disc break-words'>
                {names.map((name) => (
                  <li key={name}>{name}</li>
                ))}
              </ul>
            </>
          )}
        </Field>
      </FieldGroup>
    </Dialog>
  )
}
