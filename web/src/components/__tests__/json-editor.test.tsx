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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

import { JsonEditor } from '../json-editor'

afterEach(() => vi.unstubAllGlobals())

test('without randomUUID, added rows can be edited and deleted independently', async () => {
  vi.stubGlobal('crypto', { randomUUID: undefined })
  const user = userEvent.setup()
  const onChange = vi.fn<(value: string) => void>()
  render(<JsonEditor value='{}' onChange={onChange} />)

  await user.click(screen.getByRole('button', { name: 'Add Row' }))
  await user.click(screen.getByRole('button', { name: 'Add Row' }))
  const keys = screen.getAllByRole('textbox', { name: 'Key' })
  const values = screen.getAllByRole('textbox', { name: 'Value' })
  expect(keys).toHaveLength(2)
  await user.type(keys[0], 'first')
  await user.type(values[0], 'one')
  await user.type(keys[1], 'second')
  await user.type(values[1], 'two')
  expect(JSON.parse(onChange.mock.lastCall?.[0] ?? 'null')).toEqual({
    first: 'one',
    second: 'two',
  })

  await user.click(screen.getAllByRole('button', { name: 'Delete' })[0])
  expect(screen.getByRole('textbox', { name: 'Key' })).toHaveValue('second')
  expect(JSON.parse(onChange.mock.lastCall?.[0] ?? 'null')).toEqual({
    second: 'two',
  })
  await user.click(screen.getByRole('button', { name: 'Add Row' }))
  await user.type(screen.getAllByRole('textbox', { name: 'Key' })[1], 'third')
  await user.type(screen.getAllByRole('textbox', { name: 'Value' })[1], 'three')
  expect(JSON.parse(onChange.mock.lastCall?.[0] ?? 'null')).toEqual({
    second: 'two',
    third: 'three',
  })
})
