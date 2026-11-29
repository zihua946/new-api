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
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { JsonCodeEditor } from '@/components/json-code-editor'
import { JsonEditor } from '@/components/json-editor'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'

import type { MCPServer } from './api'
import {
  importServerNames,
  serverSchema,
  type ServerFormValues,
} from './schema'

interface ServerDialogProps {
  server?: MCPServer
  hidden: boolean
  pending: boolean
  onClose: () => void
  onSave: (value: object) => Promise<void>
}

export function ServerDialog(props: ServerDialogProps) {
  const { t } = useTranslation()
  const form = useForm<ServerFormValues>({
    resolver: zodResolver(serverSchema),
    defaultValues: {
      name: props.server?.name ?? '',
      url: props.server?.url ?? '',
      auth_mode:
        (props.server?.auth_mode as ServerFormValues['auth_mode']) ?? 'auto',
      timeout: props.server?.timeout ?? 60,
      enabled: props.server?.enabled ?? true,
      headers: '{}',
      replace_headers: !props.server,
      replace_client: false,
      issuer: '',
      client_id: '',
      client_secret: '',
      client_method: 'client_secret_post',
    },
  })
  const errors = form.formState.errors
  const replaceHeaders = form.watch('replace_headers')
  const replaceClient = form.watch('replace_client')
  const submit = async (value: ServerFormValues) => {
    await props.onSave({
      name: value.name,
      type: 'streamable-http',
      url: value.url,
      auth_mode: value.auth_mode,
      timeout: value.timeout,
      enabled: value.enabled,
      revision: props.server?.revision,
      ...(value.replace_headers
        ? { headers: JSON.parse(value.headers) as Record<string, string> }
        : {}),
      ...(value.replace_client
        ? {
            oauth_client: {
              issuer: value.issuer,
              client_id: value.client_id,
              client_secret: value.client_secret,
              token_endpoint_auth_method: value.client_method,
            },
          }
        : {}),
    })
  }
  return (
    <Dialog
      open={!props.hidden}
      onOpenChange={(open) => {
        if (!open && !props.pending) props.onClose()
      }}
      title={props.server ? t('Edit MCP server') : t('Add MCP server')}
      description={t('Connect a remote Streamable HTTP MCP server.')}
      footer={
        <>
          <Button
            variant='outline'
            disabled={props.pending}
            onClick={props.onClose}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form='mcp-server' disabled={props.pending}>
            {t('Save')}
          </Button>
        </>
      }
    >
      <form id='mcp-server' onSubmit={form.handleSubmit(submit)}>
        <FieldGroup>
          <Field data-invalid={Boolean(errors.name)}>
            <FieldLabel htmlFor='mcp-name'>{t('Server name')}</FieldLabel>
            <Input
              id='mcp-name'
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
          <Field data-invalid={Boolean(errors.url)}>
            <FieldLabel htmlFor='mcp-url'>{t('Server URL')}</FieldLabel>
            <Input
              id='mcp-url'
              placeholder='https://example.com/mcp'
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
          <Field>
            <FieldLabel htmlFor='mcp-auth'>{t('Authentication')}</FieldLabel>
            <NativeSelect
              id='mcp-auth'
              {...form.register('auth_mode')}
              disabled={props.pending}
            >
              <NativeSelectOption value='auto'>
                {t('Automatic discovery')}
              </NativeSelectOption>
              <NativeSelectOption value='oauth'>OAuth</NativeSelectOption>
              <NativeSelectOption value='headers'>
                {t('Shared headers')}
              </NativeSelectOption>
              <NativeSelectOption value='none'>
                {t('No authentication')}
              </NativeSelectOption>
            </NativeSelect>
            <FieldDescription>
              {t(
                'OAuth credentials are isolated per user. Shared headers are used for every enabled user.'
              )}
            </FieldDescription>
          </Field>
          {props.server && (
            <Field orientation='horizontal'>
              <Checkbox
                id='mcp-replace-headers'
                checked={replaceHeaders}
                disabled={props.pending}
                onCheckedChange={(checked) =>
                  form.setValue('replace_headers', checked === true)
                }
              />
              <FieldLabel htmlFor='mcp-replace-headers'>
                {t('Replace saved headers')}
              </FieldLabel>
            </Field>
          )}
          {replaceHeaders && (
            <Field data-invalid={Boolean(errors.headers)}>
              <FieldLabel>{t('Headers')}</FieldLabel>
              <JsonEditor
                value={form.watch('headers')}
                onChange={(value) =>
                  form.setValue('headers', value, { shouldValidate: true })
                }
                valueType='string'
                disabled={props.pending}
              />
              {errors.headers?.message && (
                <FieldDescription role='alert'>
                  {t(errors.headers.message)}
                </FieldDescription>
              )}
            </Field>
          )}
          <Field data-invalid={Boolean(errors.timeout)}>
            <FieldLabel htmlFor='mcp-timeout'>
              {t('Timeout (seconds)')}
            </FieldLabel>
            <Input
              id='mcp-timeout'
              type='number'
              min={1}
              max={600}
              {...form.register('timeout', { valueAsNumber: true })}
              aria-invalid={Boolean(errors.timeout)}
              disabled={props.pending}
            />
            {errors.timeout?.message && (
              <FieldDescription role='alert'>
                {t(errors.timeout.message)}
              </FieldDescription>
            )}
          </Field>
          <Field orientation='horizontal'>
            <Checkbox
              id='mcp-enabled'
              checked={form.watch('enabled')}
              disabled={props.pending}
              onCheckedChange={(checked) =>
                form.setValue('enabled', checked === true)
              }
            />
            <FieldLabel htmlFor='mcp-enabled'>
              {t('Publish in MCP marketplace')}
            </FieldLabel>
          </Field>
          <Field orientation='horizontal'>
            <Checkbox
              id='mcp-manual-client'
              checked={replaceClient}
              disabled={props.pending}
              onCheckedChange={(checked) =>
                form.setValue('replace_client', checked === true)
              }
            />
            <FieldLabel htmlFor='mcp-manual-client'>
              {t('Configure or replace OAuth client')}
            </FieldLabel>
          </Field>
          {replaceClient && (
            <>
              <Field>
                <FieldLabel htmlFor='mcp-issuer'>
                  {t('OAuth issuer')}
                </FieldLabel>
                <Input
                  id='mcp-issuer'
                  {...form.register('issuer')}
                  disabled={props.pending}
                  aria-invalid={Boolean(errors.issuer)}
                />
                {errors.issuer?.message && (
                  <FieldDescription role='alert'>
                    {t(errors.issuer.message)}
                  </FieldDescription>
                )}
              </Field>
              <Field>
                <FieldLabel htmlFor='mcp-client'>Client ID</FieldLabel>
                <Input
                  id='mcp-client'
                  {...form.register('client_id')}
                  disabled={props.pending}
                />
                <FieldDescription>
                  {t(
                    'Leave Client ID empty to use automatic client registration.'
                  )}
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor='mcp-method'>
                  {t('Client authentication method')}
                </FieldLabel>
                <NativeSelect
                  id='mcp-method'
                  {...form.register('client_method')}
                  disabled={props.pending}
                >
                  <NativeSelectOption value='client_secret_post'>
                    client_secret_post
                  </NativeSelectOption>
                  <NativeSelectOption value='client_secret_basic'>
                    client_secret_basic
                  </NativeSelectOption>
                  <NativeSelectOption value='none'>none</NativeSelectOption>
                </NativeSelect>
              </Field>
              <Field>
                <FieldLabel htmlFor='mcp-secret'>Client Secret</FieldLabel>
                <Input
                  id='mcp-secret'
                  type='password'
                  autoComplete='new-password'
                  {...form.register('client_secret')}
                  disabled={props.pending}
                  aria-invalid={Boolean(errors.client_secret)}
                />
                {errors.client_secret?.message && (
                  <FieldDescription role='alert'>
                    {t(errors.client_secret.message)}
                  </FieldDescription>
                )}
              </Field>
            </>
          )}
          {props.server && (
            <FieldDescription>
              {t(
                'Saving changes requires users to reconnect this server. Saved secrets are never displayed.'
              )}
            </FieldDescription>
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
            placeholder={
              '{"mcpServers":{"example":{"type":"streamable-http","url":"https://example.com/mcp"}}}'
            }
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
