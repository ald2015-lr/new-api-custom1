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
import { act, render, screen, within } from '@testing-library/react'
import i18next from 'i18next'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import zh from '@/i18n/locales/zh.json'

import { UptimeSparkline } from '../components/model-details-uptime-sparkline'
import {
  ModelPerfBadge,
  type ModelPerfBadgeData,
} from '../components/model-perf-badge'
import type { UptimeDayPoint } from '../lib/mock-stats'
import {
  buildStatusSlots,
  maxStatusSlots,
  statusPointGrid,
  statusSlotLayout,
  StatusWindowContext,
  type StatusSlot,
  type StatusWindow,
} from '../lib/status-bars'

// The vectors below are shared with pkg/perf_metrics/summary_test.go
// (TestStatusPointGrid, TestQuerySummaryAllPipelineVector).

/** 2026-12-23 04:32:03 UTC: when the V-PIPE and V-DRAWER summaries were read. */
const WINDOW_END = 1798000323

/** The six status points the server makes of the V-PIPE rows. */
const PIPE_POINTS = [
  { ts: 1797978900, success_rate: 75 },
  { ts: 1797979200, success_rate: 100 },
  { ts: 1797999000, success_rate: 75 },
  { ts: 1797999300, success_rate: 50 },
  { ts: 1797999900, success_rate: 100 },
  { ts: 1798000200, success_rate: 75 },
]

/** The raw drawer points of V-DRAWER. */
const DRAWER_POINTS = [
  { ts: 1798000200, success_rate: 100 },
  { ts: 1797999900, success_rate: 50 },
  { ts: 1797996300, success_rate: 100 },
  { ts: 1797996000, success_rate: 80 },
  { ts: 1797970200, success_rate: 90 },
]

/** The bars that have a rate, as [start, rate]. */
function ratedSlots(slots: StatusSlot[]) {
  return slots
    .filter((slot) => slot.rate != null)
    .map((slot) => [slot.start, slot.rate])
}

/** The V-PIPE summary of a model: one-minute buckets over six hours. */
function pipePerf(
  overrides: Partial<ModelPerfBadgeData> = {}
): ModelPerfBadgeData {
  return {
    avg_latency_ms: 1200,
    avg_tps: 42,
    success_rate: 85.71,
    window_end: WINDOW_END,
    bucket_seconds: 60,
    status_window_hours: 6,
    status_point_seconds: 300,
    status_point_count: 72,
    recent_success_series: PIPE_POINTS,
    ...overrides,
  }
}

/** Every element measures `width` px wide, as the strip does in a browser. */
function stubMeasuredWidth(width: number) {
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
    width,
    height: 18,
    x: 0,
    y: 0,
    top: 0,
    left: 0,
    right: width,
    bottom: 18,
    toJSON: () => ({}),
  } as DOMRect)
}

/** The bars of a strip, oldest first, split by whether they are grey. */
function stripBars(strip: HTMLElement) {
  const bars = [...strip.querySelectorAll('span[aria-hidden]')]
  return {
    bars,
    grey: bars.filter((bar) =>
      bar.classList.contains('bg-muted-foreground/30')
    ),
    rated: bars.filter(
      (bar) => !bar.classList.contains('bg-muted-foreground/30')
    ),
  }
}

async function setInterfaceLanguage(
  language: string,
  translation: Record<string, string> = {}
) {
  i18next.addResourceBundle(language, 'translation', translation, true, true)
  await act(() => i18next.changeLanguage(language))
}

function withStatusWindow(window: StatusWindow, node: ReactNode) {
  return (
    <StatusWindowContext.Provider value={window}>
      {node}
    </StatusWindowContext.Provider>
  )
}

beforeEach(() => {
  vi.stubEnv('TZ', 'UTC')
})

afterEach(async () => {
  vi.unstubAllEnvs()
  await act(() => i18next.changeLanguage('en'))
  for (const language of ['zhCN', 'zhTW']) {
    i18next.removeResourceBundle(language, 'translation')
  }
})

describe('status point grid (V-GRID)', () => {
  it.each([
    [60, 1, 60, 60, 0],
    [60, 6, 300, 72, 0],
    [60, 8, 420, 69, 180],
    [60, 24, 1200, 72, 0],
    [60, 168, 8400, 72, 0],
    [300, 1, 300, 12, 0],
    [300, 6, 300, 72, 0],
    [300, 7, 600, 42, 0],
    [300, 24, 1200, 72, 0],
    [300, 29, 1500, 70, 600],
    [300, 168, 8400, 72, 0],
    [3600, 1, 3600, 1, 0],
    [3600, 6, 3600, 6, 0],
    [3600, 24, 3600, 24, 0],
    [3600, 168, 10800, 56, 0],
  ])(
    'splits %i-second buckets over %i h into points of %i s, %i of them',
    (bucket, hours, pointSeconds, pointCount, extra) => {
      const grid = statusPointGrid(bucket, hours)

      expect(grid).toEqual({ pointSeconds, pointCount })
      expect(grid.pointSeconds * grid.pointCount - hours * 3600).toBe(extra)
    }
  )
})

describe('status bars by strip width (V-WIDTH)', () => {
  it.each([
    [71, 13, 12],
    [96, 17, 12],
    [106, 19, 18],
    [130, 24, 24],
    [160, 29, 24],
    [173, 31, 24],
    [200, 36, 36],
    [227, 41, 36],
    [313, 57, 36],
    [393, 71, 36],
    [394, 72, 72],
    [476, 86, 72],
    [596, 108, 72],
  ])(
    'a %i px card strip holds %i bars and draws %i of a 72-point window',
    (width, maxSlots, drawn) => {
      expect(maxStatusSlots(width, 2, 5.5)).toBe(maxSlots)
      expect(statusSlotLayout(72, 300, maxSlots).slots).toBe(drawn)
    }
  )

  it.each([
    [101, 18, 12],
    [109, 20, 12],
    [149, 27, 24],
    [190, 34, 24],
    [238, 43, 24],
  ])(
    'a %i px drawer strip holds %i bars and draws %i of 24 hours',
    (width, maxSlots, drawn) => {
      expect(maxStatusSlots(width, 2, 5.5)).toBe(maxSlots)
      expect(statusSlotLayout(24, 3600, maxSlots).slots).toBe(drawn)
    }
  )

  it.each([
    { points: 6, pointSeconds: 3600, width: 313, slots: 6, seconds: 3600 },
    { points: 42, pointSeconds: 600, width: 313, slots: 42, seconds: 600 },
    { points: 42, pointSeconds: 600, width: 106, slots: 14, seconds: 1800 },
    { points: 69, pointSeconds: 420, width: 313, slots: 34, seconds: 840 },
    { points: 69, pointSeconds: 420, width: 106, slots: 17, seconds: 1680 },
  ])(
    'draws $slots bars of $seconds s for $points points at $width px',
    (testCase) => {
      const layout = statusSlotLayout(
        testCase.points,
        testCase.pointSeconds,
        maxStatusSlots(testCase.width, 2, 5.5)
      )

      expect(layout.slots).toBe(testCase.slots)
      expect(layout.slotSeconds).toBe(testCase.seconds)
    }
  )

  it('gives an unmeasured strip 36 bars and the 71 px compact strip 18', () => {
    expect(maxStatusSlots(0, 2, 5.5)).toBe(36)
    expect(maxStatusSlots(71, 1, 4)).toBe(18)
  })
})

describe('bars from status points (V-PIPE, V-DRAWER)', () => {
  it.each([
    {
      strip: 'card 400 px',
      maxSlots: maxStatusSlots(400, 2, 5.5),
      merge: 1,
      first: 1797978900,
      newest: 1798000200,
      rated: PIPE_POINTS.map((point) => [point.ts, point.success_rate]),
    },
    {
      strip: 'card 313 px',
      maxSlots: maxStatusSlots(313, 2, 5.5),
      merge: 2,
      first: 1797979200,
      newest: 1798000200,
      rated: [
        [1797979200, 100],
        [1797999000, 62.5],
        [1797999600, 100],
        [1798000200, 75],
      ],
    },
    {
      strip: 'card 106 px',
      maxSlots: maxStatusSlots(106, 2, 5.5),
      merge: 4,
      first: 1797979200,
      newest: 1797999600,
      rated: [
        [1797979200, 100],
        [1797998400, 62.5],
        [1797999600, 87.5],
      ],
    },
    {
      strip: 'compact 71 px',
      maxSlots: maxStatusSlots(71, 1, 4),
      merge: 4,
      first: 1797979200,
      newest: 1797999600,
      rated: [
        [1797979200, 100],
        [1797998400, 62.5],
        [1797999600, 87.5],
      ],
    },
    {
      strip: 'unmeasured card',
      maxSlots: maxStatusSlots(0, 2, 5.5),
      merge: 2,
      first: 1797979200,
      newest: 1798000200,
      rated: [
        [1797979200, 100],
        [1797999000, 62.5],
        [1797999600, 100],
        [1798000200, 75],
      ],
    },
  ])('averages the points of each bar of a $strip strip', (testCase) => {
    const layout = statusSlotLayout(72, 300, testCase.maxSlots)
    const slots = buildStatusSlots(PIPE_POINTS, layout, WINDOW_END)

    expect(layout.merge).toBe(testCase.merge)
    expect(slots).toHaveLength(72 / testCase.merge)
    expect(slots[0].start).toBe(testCase.first)
    expect(slots.at(-1)?.start).toBe(testCase.newest)
    expect(ratedSlots(slots)).toEqual(testCase.rated)
  })

  it.each([
    {
      width: 190,
      first: 1797915600,
      rated: [
        [1797969600, 90],
        [1797994800, 90],
        [1797998400, 75],
      ],
    },
    {
      width: 105,
      first: 1797919200,
      rated: [
        [1797969600, 90],
        [1797991200, 90],
        [1797998400, 75],
      ],
    },
  ])('averages the drawer points of a $width px strip', (testCase) => {
    const layout = statusSlotLayout(
      24,
      3600,
      maxStatusSlots(testCase.width, 2, 5.5)
    )
    const slots = buildStatusSlots(DRAWER_POINTS, layout, WINDOW_END)

    expect(slots[0].start).toBe(testCase.first)
    expect(slots.at(-1)?.start).toBe(1797998400)
    expect(ratedSlots(slots)).toEqual(testCase.rated)
  })

  it('leaves out invalid points and keeps a zero success rate', () => {
    const layout = statusSlotLayout(72, 300, 72)
    const slots = buildStatusSlots(
      [
        { ts: 1798000200, success_rate: 0 },
        { ts: 1797999900, success_rate: Number.NaN },
        { ts: 1797999600, success_rate: 101 },
        { ts: Number.NaN, success_rate: 100 },
      ],
      layout,
      WINDOW_END
    )

    expect(ratedSlots(slots)).toEqual([[1798000200, 0]])
  })
})

describe('card status strip', () => {
  it('draws 36 bars of 10 minutes edge to edge in a 313 px strip', () => {
    stubMeasuredWidth(313)
    render(<ModelPerfBadge perf={pipePerf()} />)

    const strip = screen.getByRole('img', { name: 'Success rate' })
    const { bars, rated } = stripBars(strip)
    expect(bars).toHaveLength(36)
    expect(strip).toHaveClass('h-[18px]', 'gap-0.5')
    bars.forEach((bar) => expect(bar).toHaveClass('h-full', 'flex-1'))
    expect(rated.map((bar) => bar.className)).toEqual([
      expect.stringContaining('bg-emerald-500'),
      expect.stringContaining('bg-red-500'),
      expect.stringContaining('bg-emerald-500'),
      expect.stringContaining('bg-amber-500'),
    ])
    expect(strip.lastElementChild).toBe(rated[3])
  })

  it('titles a bar with requests by its time range and average success rate', () => {
    stubMeasuredWidth(313)
    render(<ModelPerfBadge perf={pipePerf()} />)

    const { rated } = stripBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(rated[1].getAttribute('title')).toMatch(
      /^12\/23, 04:10\sAM – 04:20\sAM · success rate 62\.50%$/
    )
  })

  it('draws periods without requests grey, titled 无请求 in Chinese', async () => {
    stubMeasuredWidth(313)
    await setInterfaceLanguage('zhCN', zh.translation)
    render(<ModelPerfBadge perf={pipePerf()} />)

    const { bars, grey } = stripBars(
      screen.getByRole('img', { name: '成功率' })
    )
    expect(grey).toHaveLength(32)
    // The second bar, 2026-12-22 22:50–23:00 UTC, had no requests.
    expect(bars[1]).toHaveClass('bg-muted-foreground/30')
    expect(bars[1].getAttribute('title')).toBe('12/22 22:50 – 23:00 · 无请求')
  })

  it.each([
    {
      language: 'zhCN',
      title: /^12\/23\s04:30 – 04:40 · success rate 75\.00%$/,
    },
    {
      language: 'zhTW',
      title: /^12\/23\s上午04:30 – 上午04:40 · success rate 75\.00%$/,
    },
  ])(
    'formats bar times for the $language interface language',
    async (testCase) => {
      stubMeasuredWidth(313)
      await setInterfaceLanguage(testCase.language)
      render(<ModelPerfBadge perf={pipePerf()} />)

      const { bars } = stripBars(
        screen.getByRole('img', { name: 'Success rate' })
      )
      expect(bars.at(-1)?.getAttribute('title')).toMatch(testCase.title)
    }
  )

  it('formats bar times again when the interface language changes', async () => {
    stubMeasuredWidth(313)
    render(<ModelPerfBadge perf={pipePerf()} />)
    const strip = screen.getByRole('img', { name: 'Success rate' })
    expect(stripBars(strip).bars.at(-1)?.getAttribute('title')).toMatch(/AM/)

    await setInterfaceLanguage('zhTW')

    expect(stripBars(strip).bars.at(-1)?.getAttribute('title')).toMatch(/上午/)
  })

  it('draws an all-grey strip next to the number when every point is older than the bars', () => {
    stubMeasuredWidth(313)
    render(
      <ModelPerfBadge
        perf={pipePerf({
          success_rate: 75,
          recent_success_series: [PIPE_POINTS[0]],
        })}
      />
    )

    const { bars, grey } = stripBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(bars).toHaveLength(36)
    expect(grey).toHaveLength(36)
    expect(screen.getByText('75.00%')).toBeVisible()
  })

  it.each([undefined, [], [{ ts: WINDOW_END, success_rate: Number.NaN }]])(
    'shows the dash for a model without valid points: %j',
    (series) => {
      render(
        <ModelPerfBadge perf={pipePerf({ recent_success_series: series })} />
      )

      const strip = screen.getByRole('img', {
        name: 'No performance data available',
      })
      expect(strip).toHaveTextContent('—')
      expect(stripBars(strip).bars).toHaveLength(0)
    }
  )

  it('shows a loading placeholder of the strip, not the dash, while the summary is pending', () => {
    render(
      withStatusWindow({ pending: true }, <ModelPerfBadge perf={undefined} />)
    )

    const strip = screen.getByRole('img', { name: 'Loading' })
    expect(strip).toHaveClass('h-[18px]', 'w-full')
    expect(strip.querySelector('[data-slot="skeleton"]')).not.toBeNull()
    expect(strip).not.toHaveTextContent('—')
    expect(
      screen.queryByRole('img', { name: 'No performance data available' })
    ).not.toBeInTheDocument()
  })

  it('shows the dash once the summary has arrived without the model', () => {
    render(
      withStatusWindow({ pending: false }, <ModelPerfBadge perf={undefined} />)
    )

    expect(
      screen.getByRole('img', { name: 'No performance data available' })
    ).toHaveTextContent('—')
  })

  it('draws periods without requests green when the site chose so, titled as without issues', () => {
    stubMeasuredWidth(313)
    render(
      withStatusWindow(
        { idleColor: 'green' },
        <ModelPerfBadge perf={pipePerf()} />
      )
    )

    const { bars, grey } = stripBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(bars).toHaveLength(36)
    expect(grey).toHaveLength(0)
    expect(bars[1]).toHaveClass('bg-emerald-500')
    expect(bars[1].getAttribute('title')).toMatch(/ · no issues$/)
    // Failures keep their colours.
    expect(
      bars.filter((bar) => !bar.classList.contains('bg-emerald-500'))
    ).toHaveLength(2)
    expect(
      screen.getByText('Status').closest('dt')?.getAttribute('title')
    ).toContain('bars without failures are green.')
  })

  it.each([
    { compact: false, bars: 36 },
    { compact: true, bars: 18 },
  ])(
    'reads "No issues" on a green strip for a model without any requests, with no made-up numbers, compact: $compact',
    (testCase) => {
      stubMeasuredWidth(313)
      render(
        withStatusWindow(
          {
            hours: 6,
            bucketSeconds: 300,
            windowEnd: WINDOW_END,
            idleColor: 'green',
          },
          <ModelPerfBadge perf={undefined} compact={testCase.compact} />
        )
      )

      const { bars } = stripBars(screen.getByRole('img', { name: 'No issues' }))
      expect(bars).toHaveLength(testCase.bars)
      bars.forEach((bar) => {
        expect(bar).toHaveClass('bg-emerald-500')
        expect(bar.getAttribute('title')).toMatch(/ · no issues$/)
      })
      expect(screen.getByText('No issues')).toBeVisible()
      expect(screen.queryByText(/%|—/)).not.toBeInTheDocument()
      expect(screen.queryByText('Latency short')).not.toBeInTheDocument()
      expect(screen.queryByText('Throughput short')).not.toBeInTheDocument()
    }
  )

  it.each([
    { compact: false, bars: 36 },
    { compact: true, bars: 18 },
  ])(
    'keeps the dashes on a grey strip for a model without any requests, compact: $compact',
    (testCase) => {
      stubMeasuredWidth(313)
      render(
        withStatusWindow(
          {
            hours: 6,
            bucketSeconds: 300,
            windowEnd: WINDOW_END,
            idleColor: 'gray',
          },
          <ModelPerfBadge perf={undefined} compact={testCase.compact} />
        )
      )

      const { bars } = stripBars(
        screen.getByRole('img', { name: 'No performance data available' })
      )
      expect(bars).toHaveLength(testCase.bars)
      bars.forEach((bar) => {
        expect(bar).toHaveClass('bg-muted-foreground/30')
        expect(bar.getAttribute('title')).toMatch(/ · no requests$/)
      })
      expect(screen.getByText('—')).toBeVisible()
      expect(screen.getByText('—s')).toBeVisible()
      expect(screen.getByText('—t/s')).toBeVisible()
      expect(screen.getByText('Latency short')).toBeInTheDocument()
      expect(screen.getByText('Throughput short')).toBeInTheDocument()
    }
  )

  it('keeps the numbers of a model with requests when idle periods are green', () => {
    stubMeasuredWidth(313)
    render(
      withStatusWindow(
        { idleColor: 'green' },
        <ModelPerfBadge
          perf={pipePerf({ avg_latency_ms: 1200, avg_tps: 42 })}
        />
      )
    )

    expect(screen.getByText('85.71%')).toBeVisible()
    expect(screen.getByText('1.20s')).toBeVisible()
    expect(screen.queryByText('No issues')).not.toBeInTheDocument()
  })

  it('keeps the loading placeholder while a summary is pending, whatever the colour', () => {
    render(
      withStatusWindow(
        { pending: true, idleColor: 'green' },
        <ModelPerfBadge perf={undefined} />
      )
    )

    expect(
      stripBars(screen.getByRole('img', { name: 'Loading' })).bars
    ).toHaveLength(0)
  })

  it('reserves the width of usual numbers while they load, so nothing moves when they arrive', () => {
    const view = render(
      withStatusWindow({ pending: true }, <ModelPerfBadge perf={undefined} />)
    )
    expect(screen.getByText('—')).toHaveClass('min-w-[7ch]')
    expect(screen.getByText('—s')).toHaveClass('min-w-[6ch]')
    expect(screen.getByText('—t/s')).toHaveClass('min-w-[8ch]')

    view.rerender(
      withStatusWindow(
        { pending: false },
        <ModelPerfBadge
          perf={pipePerf({
            success_rate: 100,
            avg_latency_ms: 21320,
            avg_tps: 123.2,
          })}
        />
      )
    )

    // Numbers as long as what is reserved: 7, 6 and 8 characters.
    expect(screen.getByText('100.00%')).toHaveClass('min-w-[7ch]')
    expect(screen.getByText('21.32s')).toHaveClass('min-w-[6ch]')
    expect(screen.getByText('123.2t/s')).toHaveClass('min-w-[8ch]')
  })

  it('gives "No issues" the room of the three numbers in a variant row, so the columns of the rows line up', () => {
    render(
      withStatusWindow(
        { idleColor: 'green' },
        <>
          <ModelPerfBadge compact perf={pipePerf()} />
          <ModelPerfBadge compact perf={undefined} />
        </>
      )
    )

    // 2.75 + 2.5 (min-w-10) + 3.25 rem and two gaps of 0.5 rem.
    expect(screen.getByText('85.71%')).toHaveClass('min-w-[2.75rem]')
    expect(screen.getByText('1.20s')).toHaveClass('min-w-10')
    expect(screen.getByText('42.0t/s')).toHaveClass('min-w-[3.25rem]')
    expect(screen.getByText('No issues')).toHaveClass('min-w-[9.5rem]')
  })

  it('draws 18 bars in the compact strip of a variant row', () => {
    render(<ModelPerfBadge compact perf={pipePerf()} />)

    const strip = screen.getByRole('img', { name: 'Success rate' })
    expect(strip).toHaveClass('h-3', 'w-[71px]', 'gap-px')
    expect(stripBars(strip).bars).toHaveLength(18)
    expect(stripBars(strip).rated).toHaveLength(3)
  })

  it('reads the grid from the summary around the card when the model data has none', () => {
    stubMeasuredWidth(313)
    render(
      withStatusWindow(
        {
          hours: 6,
          bucketSeconds: 60,
          pointSeconds: 300,
          pointCount: 72,
          windowEnd: WINDOW_END,
        },
        <ModelPerfBadge
          perf={{
            avg_latency_ms: 1200,
            avg_tps: 42,
            success_rate: 85.71,
            recent_success_series: PIPE_POINTS,
          }}
        />
      )
    )

    const { bars, rated } = stripBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(bars).toHaveLength(36)
    expect(rated).toHaveLength(4)
  })

  it.each([
    { bucket: 300, hours: 6, slots: 36 },
    { bucket: undefined, hours: undefined, slots: 6 },
  ])(
    'derives the grid of an older server from $bucket-second buckets over $hours h',
    (testCase) => {
      stubMeasuredWidth(313)
      render(
        <ModelPerfBadge
          perf={pipePerf({
            bucket_seconds: testCase.bucket,
            status_window_hours: testCase.hours,
            status_point_seconds: undefined,
            status_point_count: undefined,
          })}
        />
      )

      expect(
        stripBars(screen.getByRole('img', { name: 'Success rate' })).bars
      ).toHaveLength(testCase.slots)
    }
  )

  it.each([
    { bucket: 60, hours: 6, duration: '10 min', period: '5 min' },
    { bucket: 300, hours: 6, duration: '10 min', period: '5 min' },
    { bucket: 300, hours: 24, duration: '40 min', period: '20 min' },
    { bucket: 300, hours: 168, duration: '280 min', period: '140 min' },
    { bucket: 3600, hours: 6, duration: '1 h', period: '1 h' },
  ])(
    'explains bars of $duration made of $period periods over $hours h',
    (testCase) => {
      stubMeasuredWidth(313)
      const grid = statusPointGrid(testCase.bucket, testCase.hours)
      render(
        <ModelPerfBadge
          perf={pipePerf({
            bucket_seconds: testCase.bucket,
            status_window_hours: testCase.hours,
            status_point_seconds: grid.pointSeconds,
            status_point_count: grid.pointCount,
          })}
        />
      )

      expect(screen.getByText('Status').closest('dt')).toHaveAttribute(
        'title',
        `Success rate over the last ${testCase.hours} h. Upstream rejections (such as 400 errors) count as successful calls; slowness alone is not a failure. Each bar covers ${testCase.duration} and shows the average success rate of its ${testCase.period} periods with requests; grey bars had no requests. The newest bar includes the current period.`
      )
    }
  )

  it('names the metrics as recent rather than the last 24 hours', () => {
    render(<ModelPerfBadge compact perf={pipePerf()} />)

    expect(screen.getByLabelText('Recent performance metrics')).toBeVisible()
    expect(
      screen.queryByLabelText('Performance metrics for the last 24 hours')
    ).not.toBeInTheDocument()
  })
})

describe('drawer group sparkline', () => {
  function uptimePoints(points = DRAWER_POINTS): UptimeDayPoint[] {
    return points.map((point) => ({
      date: new Date(point.ts * 1000).toISOString(),
      uptime_pct: point.success_rate,
      incidents: point.success_rate < 100 ? 1 : 0,
      outage_minutes: 0,
    }))
  }

  it('draws 24 hourly bars with grey hours between the ones with requests', () => {
    stubMeasuredWidth(190)
    const view = render(
      <UptimeSparkline
        series={uptimePoints()}
        overallSuccessRate={99.8}
        windowEnd={WINDOW_END}
      />
    )

    const strip = screen.getByRole('img', {
      name: 'Success rate over the last 24 h: 99.80%',
    })
    const { bars, grey, rated } = stripBars(strip)
    expect(bars).toHaveLength(24)
    expect(grey).toHaveLength(21)
    expect(strip).toHaveClass('h-[18px]', 'gap-0.5')
    expect(rated.at(-1)).toBe(bars.at(-1))
    expect(bars.at(-1)?.getAttribute('title')).toMatch(
      /^12\/23, 04:00\sAM – 05:00\sAM · success rate 75\.00%$/
    )
    expect(bars[0].getAttribute('title')).toMatch(
      /^12\/22, 05:00\sAM – 06:00\sAM · no requests$/
    )
    expect(within(view.container).getByText('99.80%')).toBeVisible()
  })

  it('draws the hours without requests green when the site chose so', () => {
    stubMeasuredWidth(190)
    render(
      <UptimeSparkline
        series={uptimePoints()}
        windowEnd={WINDOW_END}
        idleColor='green'
      />
    )

    const { bars, grey } = stripBars(screen.getByRole('img'))
    expect(grey).toHaveLength(0)
    expect(bars[0]).toHaveClass('bg-emerald-500')
    expect(bars[0].getAttribute('title')).toMatch(/ · no issues$/)
  })

  it('names the strip in the interface language, with the 24 hours it covers', async () => {
    await setInterfaceLanguage('zhCN', zh.translation)
    render(
      <UptimeSparkline
        series={uptimePoints()}
        overallSuccessRate={99.8}
        windowEnd={WINDOW_END}
      />
    )

    expect(
      screen.getByRole('img', { name: '最近 24 小时成功率：99.80%' })
    ).toBeVisible()
  })

  it('draws 12 bars of two hours in a narrow cell', () => {
    stubMeasuredWidth(105)
    render(<UptimeSparkline series={uptimePoints()} windowEnd={WINDOW_END} />)

    const { bars, rated } = stripBars(screen.getByRole('img'))
    expect(bars).toHaveLength(12)
    expect(rated).toHaveLength(3)
    expect(bars.at(-1)?.getAttribute('title')).toMatch(
      /^12\/23, 04:00\sAM – 06:00\sAM · success rate 75\.00%$/
    )
  })

  it('ends the bars at the newest point when the read time is unknown', () => {
    stubMeasuredWidth(190)
    render(<UptimeSparkline series={uptimePoints()} />)

    const { bars } = stripBars(screen.getByRole('img'))
    expect(bars.at(-1)?.getAttribute('title')).toMatch(
      /^12\/23, 04:00\sAM – 05:00\sAM · success rate 75\.00%$/
    )
  })

  it('shows the dash for a group without points', () => {
    render(<UptimeSparkline series={[]} windowEnd={WINDOW_END} />)

    expect(screen.getByText('—')).toBeVisible()
    expect(screen.queryByRole('img')).not.toBeInTheDocument()
  })
})
