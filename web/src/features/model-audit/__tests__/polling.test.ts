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
import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'

import { isRunActive, pollWhileActive } from '../hooks/use-model-audit'
import type { Run } from '../types'
import { run } from './fixtures'

const KEY = ['fingerprint', 'run', 812]
const interval = pollWhileActive<Run>(10_000, (shown) =>
  isRunActive(shown.status)
)

/** The run query after fetching answer, through a real query client. */
async function queryAfter(client: QueryClient, answer: () => Promise<Run>) {
  await client
    .fetchQuery({ queryKey: KEY, queryFn: answer, retry: false })
    .catch(() => undefined)
  const query = client.getQueryCache().find<Run>({ queryKey: KEY })
  if (!query) throw new Error('query missing')
  return query
}

describe('polling a run', () => {
  it('polls every interval while the run is running', async () => {
    const client = new QueryClient()
    const query = await queryAfter(client, async () =>
      run({ status: 'running' })
    )

    expect(interval(query)).toBe(10_000)
  })

  it('stops once the run has ended', async () => {
    const client = new QueryClient()
    const query = await queryAfter(client, async () =>
      run({ status: 'succeeded' })
    )

    expect(interval(query)).toBe(false)
  })

  it('stops after a failed fetch although the last answer showed a running run', async () => {
    const client = new QueryClient()
    await queryAfter(client, async () => run({ status: 'running' }))

    const query = await queryAfter(client, () =>
      Promise.reject(new Error('network down'))
    )

    expect(query.state.data?.status).toBe('running')
    expect(interval(query)).toBe(false)
  })
})
