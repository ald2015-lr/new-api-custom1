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
import z from 'zod'

import type { ModelStatusSearch } from '../types'

/**
 * Search schema of /model-status. A value this page does not know falls
 * back to none, so a shared or stale address never breaks the page. The
 * router reads each value as JSON first, so a version typed by hand
 * (`?q=5.5`, `?q=4`) arrives as a number: it is the text of the search.
 */
export const modelStatusSearchSchema = z.object({
  q: z
    .union([z.string(), z.number().transform((value) => String(value))])
    .optional()
    .catch(undefined),
  status: z
    .enum([
      'inconsistent',
      'pending_review',
      'consistent',
      'no_result',
      'relay',
    ])
    .optional()
    .catch(undefined),
  vendor: z
    .enum(['claude', 'gpt', 'gemini', 'deepseek', 'qwen', 'glm', 'other'])
    .optional()
    .catch(undefined),
})

/** The page's filters from any search object. */
export function parseModelStatusSearch(search: unknown): ModelStatusSearch {
  const parsed = modelStatusSearchSchema.safeParse(search ?? {})
  if (!parsed.success) return {}
  const result: ModelStatusSearch = {}
  if (parsed.data.q) result.q = parsed.data.q
  if (parsed.data.status) result.status = parsed.data.status
  if (parsed.data.vendor) result.vendor = parsed.data.vendor
  return result
}
