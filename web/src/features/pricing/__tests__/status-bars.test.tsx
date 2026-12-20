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
import { act, render, screen } from '@testing-library/react'
import i18next from 'i18next'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { UptimeSparkline } from '../components/model-details-uptime-sparkline'
import {
  ModelPerfBadge,
  type ModelPerfBadgeData,
} from '../components/model-perf-badge'
import type { UptimeDayPoint } from '../lib/mock-stats'

// 2026-09-14 04:00 UTC; bar titles are read in UTC below.
const START = Date.UTC(2026, 8, 14, 4, 0) / 1000

/** `count` points of `step` seconds from START, oldest first. */
function series(count: number, step: number, rate = 100) {
  return Array.from({ length: count }, (_, index) => ({
    ts: START + index * step,
    success_rate: rate,
  }))
}

function perf(overrides: Partial<ModelPerfBadgeData>): ModelPerfBadgeData {
  return {
    avg_latency_ms: 1200,
    avg_tps: 42,
    success_rate: 99.5,
    ...overrides,
  }
}

/** Every element measures `width` px wide, as the strip does in a browser. */
function stubMeasuredWidth(width: number) {
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
    width,
    height: 12,
    x: 0,
    y: 0,
    top: 0,
    left: 0,
    right: width,
    bottom: 12,
    toJSON: () => ({}),
  } as DOMRect)
}

/** Data bars carry a title; the muted placeholders before them do not. */
function stripBars(strip: HTMLElement) {
  const children = [...strip.children]
  return {
    bars: children.filter((child) => child.hasAttribute('title')),
    placeholders: children.filter((child) => !child.hasAttribute('title')),
  }
}

async function setInterfaceLanguage(language: string) {
  if (!i18next.hasResourceBundle(language, 'translation')) {
    i18next.addResourceBundle(language, 'translation', {})
  }
  await act(() => i18next.changeLanguage(language))
}

beforeEach(() => {
  vi.stubEnv('TZ', 'UTC')
})

afterEach(async () => {
  vi.unstubAllEnvs()
  await act(() => i18next.changeLanguage('en'))
})

describe('card status bars', () => {
  it.each([
    { width: 200, compact: false, expected: 50 },
    { width: 2000, compact: false, expected: 72 },
    { width: 20, compact: false, expected: 12 },
    { width: 71, compact: true, expected: 24 },
  ])(
    'shows the newest $expected bars in a $width px strip (compact: $compact)',
    (testCase) => {
      stubMeasuredWidth(testCase.width)
      // The 8 oldest points failed; only newer points may be shown.
      const points = [...series(8, 300, 0), ...series(72, 300)].map(
        (point, index) => ({ ...point, ts: START + index * 300 })
      )
      render(
        <ModelPerfBadge
          compact={testCase.compact}
          perf={perf({ bucket_seconds: 300, recent_success_series: points })}
        />
      )

      const strip = screen.getByRole('img', { name: 'Success rate' })
      const { bars, placeholders } = stripBars(strip)
      expect(bars).toHaveLength(testCase.expected)
      expect(placeholders).toHaveLength(0)
      bars.forEach((bar) => expect(bar).toHaveClass('bg-emerald-500'))
    }
  )

  it('pads a short series with placeholders on the left of a measured strip', () => {
    stubMeasuredWidth(200)
    render(
      <ModelPerfBadge
        perf={perf({
          bucket_seconds: 300,
          recent_success_series: series(5, 300),
        })}
      />
    )

    const strip = screen.getByRole('img', { name: 'Success rate' })
    const { bars, placeholders } = stripBars(strip)
    expect(bars).toHaveLength(5)
    expect(placeholders).toHaveLength(45)
    expect(strip.firstElementChild).toBe(placeholders[0])
    expect(strip.lastElementChild).toBe(bars[4])
    expect(placeholders[0]).toHaveClass('bg-muted')
    expect(placeholders[0]).toHaveAttribute('aria-hidden')
  })

  it.each([
    {
      bucket: 300,
      step: 300,
      title: /^9\/14, 04:05\sAM – 04:10\sAM · success rate 99\.50%$/,
    },
    {
      bucket: 3600,
      step: 3600,
      title: /^9\/14, 05:00\sAM – 06:00\sAM · success rate 99\.50%$/,
    },
    {
      bucket: undefined,
      step: 3600,
      title: /^9\/14, 05:00\sAM – 06:00\sAM · success rate 99\.50%$/,
    },
  ])(
    'titles each bar with its time range for $bucket-second buckets',
    (testCase) => {
      render(
        <ModelPerfBadge
          perf={perf({
            bucket_seconds: testCase.bucket,
            recent_success_series: series(2, testCase.step, 99.5),
          })}
        />
      )

      const { bars } = stripBars(
        screen.getByRole('img', { name: 'Success rate' })
      )
      expect(bars[1].getAttribute('title')).toMatch(testCase.title)
    }
  )

  it.each([
    {
      language: 'zhCN',
      title: /^9\/14\s04:05 – 04:10 · success rate 99\.50%$/,
    },
    {
      language: 'zhTW',
      title: /^9\/14\s上午04:05 – 上午04:10 · success rate 99\.50%$/,
    },
  ])(
    'formats bar times for the $language interface language',
    async (testCase) => {
      await setInterfaceLanguage(testCase.language)
      render(
        <ModelPerfBadge
          perf={perf({
            bucket_seconds: 300,
            recent_success_series: series(2, 300, 99.5),
          })}
        />
      )

      const { bars } = stripBars(
        screen.getByRole('img', { name: 'Success rate' })
      )
      expect(bars[1].getAttribute('title')).toMatch(testCase.title)
    }
  )

  it('formats bar times again when the interface language changes', async () => {
    render(
      <ModelPerfBadge
        perf={perf({
          bucket_seconds: 300,
          recent_success_series: series(2, 300, 99.5),
        })}
      />
    )
    const strip = screen.getByRole('img', { name: 'Success rate' })
    expect(stripBars(strip).bars[1].getAttribute('title')).toMatch(/AM/)

    await setInterfaceLanguage('zhTW')

    expect(stripBars(strip).bars[1].getAttribute('title')).toMatch(/上午/)
  })

  it.each([
    { bucket: 60, duration: '1 minute' },
    { bucket: 300, duration: '5 minutes' },
    { bucket: 3600, duration: '1 hour' },
    { bucket: undefined, duration: '1 hour' },
    { bucket: 120, duration: '1 hour' },
  ])(
    'explains that each bar covers $duration for $bucket-second buckets',
    (testCase) => {
      render(
        <ModelPerfBadge
          perf={perf({
            bucket_seconds: testCase.bucket,
            recent_success_series: series(2, 300),
          })}
        />
      )

      expect(screen.getByText('Status').closest('dt')).toHaveAttribute(
        'title',
        `Success rate over the last 6 h, counting at most the newest 72 periods with traffic. Upstream rejections (such as 400 errors) count as successful calls; slowness alone is not a failure. Each bar covers ${testCase.duration} with traffic; the newest includes the current period.`
      )
    }
  )

  it.each([
    { window: undefined, hours: 6 },
    { window: 6, hours: 6 },
    { window: 24, hours: 24 },
    { window: 168, hours: 168 },
  ])(
    'names the $hours-hour status window when the server reports $window',
    (testCase) => {
      render(
        <ModelPerfBadge
          perf={perf({
            bucket_seconds: 300,
            status_window_hours: testCase.window,
            recent_success_series: series(2, 300),
          })}
        />
      )

      expect(screen.getByText('Status').closest('dt')).toHaveAttribute(
        'title',
        expect.stringMatching(
          new RegExp(`^Success rate over the last ${testCase.hours} h, `)
        )
      )
    }
  )

  it('names the metrics as recent rather than the last 24 hours', () => {
    render(<ModelPerfBadge compact perf={perf({ bucket_seconds: 300 })} />)

    expect(screen.getByLabelText('Recent performance metrics')).toBeVisible()
    expect(
      screen.queryByLabelText('Performance metrics for the last 24 hours')
    ).not.toBeInTheDocument()
  })
})

describe('drawer group sparkline', () => {
  function uptimePoints(count: number): UptimeDayPoint[] {
    return series(count, 300).map((point, index) => ({
      date: new Date(point.ts * 1000).toISOString(),
      uptime_pct: index === count - 1 ? 50 : 100,
      incidents: index === count - 1 ? 1 : 0,
      outage_minutes: 0,
    }))
  }

  it('shows only the newest bars that fit the table cell', () => {
    stubMeasuredWidth(100)
    // A day of 5-minute points: 288, far more than the cell holds.
    render(
      <UptimeSparkline
        size='sm'
        series={uptimePoints(288)}
        overallSuccessRate={99.8}
        bucketSeconds={300}
      />
    )

    const { bars, placeholders } = stripBars(screen.getByRole('img'))
    // 3 px bars, 1 px apart: (100 + 1) / 4 = 25.
    expect(bars).toHaveLength(25)
    expect(placeholders).toHaveLength(0)
    expect(bars[24].getAttribute('title')).toMatch(
      /^9\/15, 03:55\sAM – 04:00\sAM · success rate 50\.00%$/
    )
    expect(screen.getByText('99.80%')).toBeVisible()
  })

  it('pads a short group series with placeholders before its bars', () => {
    stubMeasuredWidth(100)
    render(
      <UptimeSparkline size='sm' series={uptimePoints(3)} bucketSeconds={300} />
    )

    const strip = screen.getByRole('img')
    const { bars, placeholders } = stripBars(strip)
    expect(bars).toHaveLength(3)
    expect(placeholders).toHaveLength(22)
    expect(strip.lastElementChild).toBe(bars[2])
  })
})
