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
import { useState } from 'react'

import { MailTestDialog } from '../components/mail-test-dialog'
import type { MailTest, UpdateOptionResponse } from '../types'
import {
  useUpdateOption,
  type PresentSaveError,
  type SaveRequest,
} from './use-update-option'

/**
 * useUpdateOption for settings that sign-ins with an email code depend on: the
 * server saves them only with the code of a test email. `mailTestDialog`, which
 * the form has to render, asks for it while the save is pending.
 */
export function useMailTestedUpdate(presentError?: PresentSaveError) {
  const [waiting, setWaiting] = useState<{
    request: SaveRequest
    test: MailTest
    onSaved: (response: UpdateOptionResponse) => void
    onFailed: (error: unknown) => void
  } | null>(null)

  const updateOption = useUpdateOption(
    presentError,
    (request, test) =>
      new Promise((onSaved, onFailed) =>
        setWaiting({ request, test, onSaved, onFailed })
      )
  )

  return {
    updateOption,
    mailTestDialog: waiting && (
      <MailTestDialog
        key={waiting.test.flow_token}
        request={waiting.request}
        test={waiting.test}
        onSaved={(response) => {
          setWaiting(null)
          waiting.onSaved(response)
        }}
        onFailed={(error) => {
          setWaiting(null)
          waiting.onFailed(error)
        }}
      />
    ),
  }
}
