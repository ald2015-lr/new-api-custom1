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
import { render } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'

import {
  LatencyTrendChart,
  UptimeTrendChart,
} from '../components/model-details-charts'

type TooltipPattern = {
  title: { value: (datum: unknown) => string }
  content: { key: string; value: (datum: unknown) => string }[]
}

type CapturedSpec = {
  data: { values: Record<string, unknown>[] }[]
  axes: { orient: string; label: { formatMethod?: (val: string) => string } }[]
  tooltip: { mark: TooltipPattern; dimension: TooltipPattern }
}

const specs = vi.hoisted(() => [] as unknown[])

vi.mock('@visactor/react-vchart', () => ({
  VChart: (props: { spec: unknown }) => {
    specs.push(props.spec)
    return null
  },
}))
vi.mock('@/lib/use-chart-theme', () => ({
  useChartTheme: () => ({ resolvedTheme: 'light', themeReady: true }),
}))

beforeEach(() => {
  specs.length = 0
})

function lastSpec(): CapturedSpec {
  return specs.at(-1) as CapturedSpec
}

// Local times, so the expected labels do not depend on the test machine's zone.
function at(day: number, hour: number, minute: number): string {
  return new Date(2026, 11, day, hour, minute).toISOString()
}

it('gives each five-minute latency point its own category, labelled with its minute, even at the same time on two days', () => {
  const times = [at(19, 14, 0), at(19, 14, 5), at(20, 14, 0), at(20, 14, 5)]
  render(
    <LatencyTrendChart
      series={times.map((timestamp, index) => ({
        timestamp,
        group: 'latency',
        ttft_ms: 100 + index,
      }))}
    />
  )

  const spec = lastSpec()
  const categories = spec.data[0].values.map((value) => String(value.time))
  expect(new Set(categories).size).toBe(4)
  const bottom = spec.axes.find((axis) => axis.orient === 'bottom')
  expect(
    categories.map((value) => bottom?.label.formatMethod?.(value))
  ).toEqual(['14:00', '14:05', '14:00', '14:05'])
  expect(spec.tooltip.mark.title.value(spec.data[0].values[1])).toBe('14:05')
})

it('titles the latency tooltip with the point time whether the pointer is on the point or anywhere over its time', () => {
  render(
    <LatencyTrendChart
      series={[
        { timestamp: at(20, 14, 0), group: 'latency', ttft_ms: 812.4 },
        { timestamp: at(20, 14, 5), group: 'latency', ttft_ms: 1200.6 },
      ]}
    />
  )

  const spec = lastSpec()
  const datum = spec.data[0].values[1]
  for (const pattern of [spec.tooltip.mark, spec.tooltip.dimension]) {
    expect(pattern.title.value(datum)).toBe('14:05')
    expect(pattern.content.map((line) => line.value(datum))).toEqual([
      '1201 ms',
    ])
  }
  expect(spec.tooltip.dimension.content[0].key).toBe(
    spec.tooltip.mark.content[0].key
  )
})

it('labels every five-minute uptime point of one hour differently', () => {
  render(
    <UptimeTrendChart
      series={Array.from({ length: 12 }, (_, index) => ({
        date: at(20, 14, index * 5),
        uptime_pct: 100,
        incidents: 0,
        outage_minutes: 0,
      }))}
    />
  )

  const labels = lastSpec().data[0].values.map((value) => String(value.date))
  expect(new Set(labels).size).toBe(12)
})
