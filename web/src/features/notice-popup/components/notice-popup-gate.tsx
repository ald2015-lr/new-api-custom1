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
import { useNoticePopupGate } from '../hooks/use-notice-popup-gate'

/**
 * Shows the published System Notice once per account (signed in) or per
 * browser (signed out). Lives in the root layout; the dialog itself is a
 * separate chunk that loads only when there is a popup to show.
 */
export function NoticePopupGate() {
  const gate = useNoticePopupGate()
  if (!gate.Dialog || !gate.popup) return null
  return (
    <gate.Dialog
      key={gate.popup.opening}
      open={gate.popup.open}
      content={gate.popup.content}
      publishedAt={gate.popup.publishedAt}
      onAcknowledge={gate.acknowledge}
    />
  )
}
