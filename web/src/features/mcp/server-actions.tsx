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
import { ChevronDown, FileJson, Pencil, Plus } from 'lucide-react'
import { lazy } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'

export function AddServerMenu(props: {
  pending: boolean
  onManual: () => void
  onImport: () => void
}) {
  const { t } = useTranslation()
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={<Button className='rounded-full px-5' />}
        disabled={props.pending}
      >
        <Plus aria-hidden='true' />
        {t('Add MCP server')}
        <ChevronDown aria-hidden='true' />
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end' className='w-max'>
        <DropdownMenuGroup>
          <DropdownMenuItem onClick={props.onManual}>
            <Pencil aria-hidden='true' />
            {t('Manually enter configuration')}
          </DropdownMenuItem>
          <DropdownMenuItem onClick={props.onImport}>
            <FileJson aria-hidden='true' />
            {t('Paste JSON configuration')}
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export const ServerEditor = lazy(() => import('./server-dialog'))

export function ServerPagination({
  total,
  page,
  pending,
  onPage,
}: {
  total?: number
  page: number
  pending: boolean
  onPage: (page: number) => void
}) {
  const { t } = useTranslation()
  if (total === undefined || (total <= 50 && page === 1)) return null
  return (
    <div className='flex justify-end gap-2'>
      <Button
        variant='outline'
        disabled={page <= 1 || pending}
        onClick={() => onPage(page - 1)}
      >
        {t('Previous')}
      </Button>
      <Button
        variant='outline'
        disabled={page * 50 >= total || pending}
        onClick={() => onPage(page + 1)}
      >
        {t('Next')}
      </Button>
    </div>
  )
}
