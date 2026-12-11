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
import { describe, expect, it } from 'vitest'

import { latestIncidentEvent } from '../lib/incidents'
import type { Incident } from '../types'

/** An incident as GET /incidents lists it: without its actions. */
function listed(overrides: Partial<Incident> = {}): Incident {
  return {
    id: 1,
    model_key: '[Build]gemini-3.8-flash',
    opened_at: 1765400000,
    resolved_at: 0,
    recovered_at: 0,
    actions: null,
    ...overrides,
  }
}

describe('latest incident event of a listed incident', () => {
  it('is opened while the model has not recovered and root has not resolved it', () => {
    expect(latestIncidentEvent(listed())).toBe('opened')
  })

  it('is recovered once the model left the inconsistent state', () => {
    expect(latestIncidentEvent(listed({ recovered_at: 1765500000 }))).toBe(
      'recovered'
    )
  })

  it('is resolved once root resolved it, also after a recovery', () => {
    expect(
      latestIncidentEvent(
        listed({ recovered_at: 1765500000, resolved_at: 1765600000 })
      )
    ).toBe('resolved')
    expect(latestIncidentEvent(listed({ resolved_at: 1765600000 }))).toBe(
      'resolved'
    )
  })
})
