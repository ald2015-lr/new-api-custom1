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
import type { TFunction } from 'i18next'

import {
  getServerErrorMessage,
  isAnswerMissing,
} from '@/lib/server-error-message'

import type { LoginEmailProblem } from '../hooks/use-login-email-code'

/** What the page says about a failed request of the mailed code step. */
export function loginEmailProblemText(
  t: TFunction,
  problem: LoginEmailProblem
): string {
  if (isAnswerMissing(problem.error)) {
    return problem.part === 'code'
      ? t('The server did not answer. Try again.')
      : t(
          'The server did not answer, so it is not known whether the code was sent.'
        )
  }
  return getServerErrorMessage(problem.error)
}
