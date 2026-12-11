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
import type { Incident } from '../types'

/**
 * The latest lifecycle event of an incident, read from its timestamps:
 * GET /incidents lists incidents without their actions, so the list cannot
 * take it from the last action.
 */
export function latestIncidentEvent(
  incident: Incident
): 'opened' | 'recovered' | 'resolved' {
  if (incident.resolved_at > 0) return 'resolved'
  if (incident.recovered_at > 0) return 'recovered'
  return 'opened'
}
