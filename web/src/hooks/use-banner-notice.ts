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
import { useQuery } from '@tanstack/react-query'

import { readBannerNotice } from '@/lib/banner-notice'
import { readCachedStatus, statusQueryOptions } from '@/lib/status-query'

/**
 * The banner notice to show now, or '' while there is none. It comes with
 * the shared `/api/status` query; as long as that has not answered (it is on
 * its way or it failed), the snapshot of the last visit answers, so the first
 * paint already has the banner.
 *
 * A page left open learns of a change from the once-a-minute check of
 * `useNoticePopupGate`, which refetches the status.
 */
export function useBannerNotice(): string {
  const { data } = useQuery({ ...statusQueryOptions, select: readBannerNotice })
  return data ?? readBannerNotice(readCachedStatus())
}
