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
import * as z from 'zod'

import { REJECT_CODES } from '@/features/usage-logs/constants'
import type { RejectTexts } from '@/features/usage-logs/types'

import { safeJsonParse } from '../utils/json-parser'

const LABEL_MAX_LENGTH = 20
const EXPLANATION_MAX_LENGTH = 500

/**
 * Whether the trimmed text has at most max characters as the reader sees them:
 * an emoji made of several code points is one. The server counts the same way.
 */
function fitsLength(text: string, max: number): boolean {
  const trimmed = text.trim()
  const characters =
    typeof Intl.Segmenter === 'function'
      ? new Intl.Segmenter().segment(trimmed)
      : trimmed
  return [...characters].length <= max
}

const rejectTextSchema = z.object({
  label: z.string().refine((text) => fitsLength(text, LABEL_MAX_LENGTH), {
    message: 'Enter at most 20 characters',
  }),
  explanation: z
    .string()
    .refine((text) => fitsLength(text, EXPLANATION_MAX_LENGTH), {
      message: 'Enter at most 500 characters',
    }),
})

export const rejectTextsSchema = z.object({
  refusal: rejectTextSchema,
  content_filter: rejectTextSchema,
  prompt_blocked: rejectTextSchema,
  empty_answer: rejectTextSchema,
} satisfies Record<(typeof REJECT_CODES)[number], typeof rejectTextSchema>)

export type RejectTextsFormValues = z.infer<typeof rejectTextsSchema>

/** The form values of the stored option, a JSON object without empty texts. */
export function parseRejectTexts(value: string): RejectTextsFormValues {
  const texts = safeJsonParse<RejectTexts | null>(value)
  const formValues = (code: (typeof REJECT_CODES)[number]) => ({
    label: texts?.[code]?.label ?? '',
    explanation: texts?.[code]?.explanation ?? '',
  })
  return {
    refusal: formValues('refusal'),
    content_filter: formValues('content_filter'),
    prompt_blocked: formValues('prompt_blocked'),
    empty_answer: formValues('empty_answer'),
  }
}

/** The option value of the form values: trimmed, without empty texts. */
export function serializeRejectTexts(values: RejectTextsFormValues): string {
  const texts: RejectTexts = {}
  for (const code of REJECT_CODES) {
    const label = values[code].label.trim()
    const explanation = values[code].explanation.trim()
    if (label || explanation) {
      texts[code] = {
        ...(label && { label }),
        ...(explanation && { explanation }),
      }
    }
  }
  return JSON.stringify(texts)
}
