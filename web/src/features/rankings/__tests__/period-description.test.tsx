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
import { expect, it, vi } from 'vitest'

import { MarketShareSection } from '../components/market-share-section'
import { ModelsSection } from '../components/models-section'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
// The theme is loaded in the background, and would still be after the test.
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

// The server answers "week" with the last 7 days, one bar a day.
it('describes the week as the last 7 days', () => {
  render(
    <>
      <ModelsSection
        history={{ points: [], models: [], buckets: 0 }}
        rows={[]}
        period='week'
      />
      <MarketShareSection
        history={{ points: [], vendors: [], buckets: 0 }}
        rows={[]}
        period='week'
      />
    </>
  )

  expect(
    screen.getByText('Daily token usage by model across the last 7 days')
  ).toBeVisible()
  expect(
    screen.getByText('Token share by model author across the last 7 days')
  ).toBeVisible()
})
