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
import { act, cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, describe, expect, it, vi } from 'vitest'

import zh from '@/i18n/locales/zh.json'

import { ModelCard } from '../components/model-card'
import type { PublicModelSummary } from '../types'
import { summary } from './fixtures'

function renderCard(
  overrides: Partial<PublicModelSummary> = {},
  handlers: {
    onOpenRecord?: (item: PublicModelSummary) => void
    onOpenDetails?: (item: PublicModelSummary) => void
  } = {}
) {
  const item = summary(overrides)
  render(
    <ModelCard
      item={item}
      position={1}
      total={1}
      onOpenRecord={handlers.onOpenRecord ?? vi.fn()}
      onOpenDetails={handlers.onOpenDetails ?? vi.fn()}
    />
  )
  return screen.getByRole('article')
}

function badgeOf(card: HTMLElement): HTMLElement {
  const badge = card.querySelector<HTMLElement>('[data-slot="status-badge"]')
  if (!badge) throw new Error('no status badge')
  return badge
}

afterEach(() => {
  vi.useRealTimers()
})

describe('status badge', () => {
  it.each<[string, Partial<PublicModelSummary>, string, string]>([
    [
      'quick consistent',
      { state: 'consistent', basis: 'quick', reason: 'quick_consistent' },
      'No mismatch found (quick check)',
      'text-emerald-700',
    ],
    [
      'deep consistent',
      { state: 'consistent', basis: 'deep', reason: 'passes_in_window' },
      'Matches the official model (deep comparison)',
      'text-emerald-700',
    ],
    [
      'pending review',
      { state: 'pending_review', basis: 'quick', reason: 'quick_unconfirmed' },
      'Pending review',
      'text-amber-800',
    ],
    [
      'confirmed mismatch',
      { state: 'inconsistent', basis: 'quick', reason: 'quick_confirmed' },
      'Does not match (confirmed)',
      'text-red-700',
    ],
    [
      'stale',
      { state: 'insufficient', basis: 'quick', reason: 'quick_stale' },
      'Result out of date',
      'text-muted-foreground',
    ],
    [
      'unsupported',
      { state: 'insufficient', basis: 'quick', reason: 'quick_unsupported' },
      'Not supported by quick check',
      'text-muted-foreground',
    ],
    [
      'alias',
      { state: 'insufficient', basis: 'quick', reason: 'quick_alias' },
      'Cannot be verified',
      'text-muted-foreground',
    ],
    [
      'deep insufficient',
      { state: 'insufficient', basis: 'deep', reason: 'too_few_passes' },
      'Insufficient evidence',
      'text-muted-foreground',
    ],
    [
      'not tested',
      { state: 'not_audited', basis: '', reason: '' },
      'Not tested yet',
      'text-muted-foreground',
    ],
    [
      'relay',
      { state: 'relay', basis: '', reason: '' },
      'Relay line',
      'text-sky-700',
    ],
  ])('%s shows "%s" in a readable tone', (_case, overrides, label, tone) => {
    const badge = badgeOf(renderCard(overrides))

    expect(badge).toHaveTextContent(label)
    expect(badge).toHaveClass(tone)
    expect(badge.querySelector('svg')).not.toBeNull()
  })

  it('an unknown state from a newer server shows its raw code without an icon', () => {
    const badge = badgeOf(
      renderCard({ state: 'frozen' as PublicModelSummary['state'] })
    )

    expect(badge).toHaveTextContent('frozen')
    expect(badge.querySelector('svg')).toBeNull()
  })

  it('a long label wraps inside the pill instead of a fixed height', () => {
    const badge = badgeOf(renderCard({ state: 'consistent', basis: 'deep' }))

    expect(badge).toHaveClass('whitespace-normal', 'h-auto')
    expect(badge).not.toHaveClass('h-6')
  })

  it('the badge is not a copy button', async () => {
    const card = renderCard()

    expect(badgeOf(card)).not.toHaveAttribute(
      'title',
      expect.stringMatching(/copy/i)
    )
  })

  it('the name takes the free space so that the badge drops below only when both do not fit', () => {
    renderCard({ name: 'claude-opus-4-7' })

    expect(
      screen.getByRole('heading', { name: 'claude-opus-4-7' })
    ).toHaveClass('flex-[1_1_auto]')
  })
})

describe('sentence', () => {
  it.each<[string, Partial<PublicModelSummary>, string]>([
    [
      'deep, every audit passed',
      {
        basis: 'deep',
        reason: 'passes_in_window',
        audits_in_window: 4,
        passes_in_window: 4,
      },
      'Every recent audit passed (4 in total).',
    ],
    [
      'deep, some audits passed',
      {
        basis: 'deep',
        reason: 'passes_in_window',
        audits_in_window: 5,
        passes_in_window: 3,
      },
      '3 of the last 5 audits passed; none of the others found a confirmed problem.',
    ],
    [
      'deep pending review',
      {
        state: 'pending_review',
        basis: 'deep',
        reason: 'review_pending',
        event_day: '2026-12-11',
      },
      'Dec 11: an audit did not pass, and a review with a new set of questions is under way. No conclusion until it is done.',
    ],
    [
      'deep confirmed reject',
      {
        state: 'inconsistent',
        basis: 'deep',
        reason: 'confirmed_reject',
        clear_passes: 3,
      },
      'A review confirmed that it does not match the official model, and the site is handling it. It recovers only after 3 audits in a row pass.',
    ],
    [
      'deep incident open',
      {
        state: 'inconsistent',
        basis: 'deep',
        reason: 'incident_open',
        clear_passes: 3,
      },
      'Recent audits have passed in a row and the site is closing the case; until then it still shows as not matching.',
    ],
    [
      'deep awaiting clear passes',
      {
        state: 'inconsistent',
        basis: 'deep',
        reason: 'awaiting_clear_passes',
        clear_passes: 3,
      },
      'It was confirmed not to match before. It recovers only after 3 audits in a row pass.',
    ],
    [
      'deep baseline stale',
      { state: 'insufficient', basis: 'deep', reason: 'baseline_stale' },
      'The official reference is being updated, so there is no conclusion for now.',
    ],
    [
      'deep review unconfirmed',
      { state: 'insufficient', basis: 'deep', reason: 'review_unconfirmed' },
      'An anomaly is waiting for a confirmation audit, so there is no conclusion for now.',
    ],
    [
      'deep insufficient otherwise',
      { state: 'insufficient', basis: 'deep', reason: 'too_few_passes' },
      'Recent audits did not give enough valid evidence to tell yet.',
    ],
    [
      'quick consistent, family-only vendor',
      { vendor: 'deepseek', name: 'deepseek-v4' },
      'Quick checks confirm it belongs to the DeepSeek family; they cannot tell the exact model.',
    ],
    [
      'quick consistent, gpt, several passes',
      {
        vendor: 'gpt',
        audits_in_window: 3,
        passes_in_window: 3,
        window_days: 14,
      },
      'In 3 quick checks over the last 14 days, the upstream reported the claimed model.',
    ],
    [
      'quick consistent, gpt, one check',
      { vendor: 'gpt', audits_in_window: 1, passes_in_window: 1 },
      'In the latest quick check (Dec 10), the upstream reported the claimed model.',
    ],
    [
      'quick consistent, gpt, not every check passed',
      { vendor: 'gpt', audits_in_window: 3, passes_in_window: 2 },
      'In the latest quick check (Dec 10), the upstream reported the claimed model.',
    ],
    [
      'quick consistent, other vendor, several passes',
      {
        vendor: 'claude',
        audits_in_window: 2,
        passes_in_window: 2,
        window_days: 14,
      },
      'Quick checks found nothing that contradicts its claim (2 in the last 14 days).',
    ],
    [
      'quick consistent, other vendor, one check',
      { vendor: 'gemini', audits_in_window: 1, passes_in_window: 1 },
      'The latest quick check (Dec 10) found nothing that contradicts its claim.',
    ],
    [
      'quick pending review',
      {
        state: 'pending_review',
        reason: 'quick_unconfirmed',
        event_day: '2026-12-11',
      },
      'Dec 11: a quick check found signs of another model. It is checked again on another day; no conclusion until then.',
    ],
    [
      'quick confirmed mismatch',
      { state: 'inconsistent', reason: 'quick_confirmed', clear_passes: 2 },
      'Quick checks on two different days found the same signs of another model. It recovers only after quick checks pass on two different days.',
    ],
    [
      'quick inconclusive',
      { state: 'insufficient', reason: 'quick_inconclusive' },
      'The latest quick check did not reach a clear result, so there is no conclusion for now.',
    ],
    [
      'quick no reading',
      { state: 'insufficient', reason: 'quick_no_reading' },
      'The latest quick check got too little usable data to tell.',
    ],
    [
      'quick unsupported',
      { state: 'insufficient', reason: 'quick_unsupported' },
      'Quick checks cannot verify this model yet.',
    ],
    [
      'quick alias',
      { state: 'insufficient', reason: 'quick_alias' },
      'This name does not say which model it is, so quick checks cannot verify it for you.',
    ],
    [
      'quick stale',
      { state: 'insufficient', reason: 'quick_stale', window_days: 14 },
      'The last quick check was more than 14 days ago; waiting for a new check.',
    ],
    [
      'not tested',
      { state: 'not_audited', basis: '', reason: '', last_checked_day: '' },
      'No check result yet.',
    ],
    [
      'relay',
      { state: 'relay', basis: '', reason: '' },
      'This line goes through a relay that adds its own instructions, so this page does not show whether it matches the official model.',
    ],
  ])('%s', (_case, overrides, sentence) => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
    const card = renderCard(overrides)

    expect(card).toHaveAccessibleDescription(expect.stringContaining(sentence))
  })

  it('a quick mismatch never says the site is handling it', () => {
    const card = renderCard({
      state: 'inconsistent',
      reason: 'quick_confirmed',
      clear_passes: 2,
    })

    expect(card).not.toHaveTextContent('the site is handling it')
  })
})

describe('extra lines', () => {
  it('a paused name says its regular checks stopped', () => {
    renderCard({
      paused: true,
      state: 'inconsistent',
      reason: 'quick_confirmed',
    })

    expect(
      screen.getByText(
        'Regular checks of this model have stopped; this result stays until the issue is cleared.'
      )
    ).toBeInTheDocument()
  })

  it('a deep result names the models it cannot be told apart from', () => {
    renderCard({
      basis: 'deep',
      reason: 'passes_in_window',
      deep: true,
      indistinguishable_from: ['model-a', 'model-b'],
    })

    expect(
      screen.getByText('Our checks cannot tell it apart from: model-a, model-b')
    ).toBeInTheDocument()
  })

  it('a quick result never shows the indistinguishable line', () => {
    renderCard({ basis: 'quick', indistinguishable_from: ['model-a'] })

    expect(
      screen.queryByText(/Our checks cannot tell it apart from/)
    ).not.toBeInTheDocument()
  })
})

describe('meta line', () => {
  it('shows the last check day as a machine-readable date', () => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
    const card = renderCard({ last_checked_day: '2026-12-10' })

    const time = within(card).getByText('Last checked Dec 10')
    expect(time.tagName).toBe('TIME')
    expect(time).toHaveAttribute('dateTime', '2026-12-10')
  })

  it('omits the last check when there is none', () => {
    renderCard({
      state: 'not_audited',
      reason: '',
      basis: '',
      last_checked_day: '',
    })

    expect(screen.queryByText(/Last checked/)).not.toBeInTheDocument()
  })

  it.each([
    ['zhCN', '12月10日'],
    ['zhTW', '12月10日'],
    ['fr', '10 déc.'],
  ])(
    'formats the day for %s without the current year',
    async (language, day) => {
      vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
      i18next.addResourceBundle(language, 'translation', { Other: 'x' })
      await act(() => i18next.changeLanguage(language))
      try {
        renderCard({ last_checked_day: '2026-12-10' })

        expect(screen.getByText(`Last checked ${day}`)).toBeInTheDocument()
      } finally {
        await act(() => i18next.changeLanguage('en'))
        i18next.removeResourceBundle(language, 'translation')
      }
    }
  )

  it('writes the Chinese sentences with no space around a day or a vendor name', async () => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
    i18next.addResourceBundle('zhCN', 'translation', zh.translation)
    await act(() => i18next.changeLanguage('zhCN'))
    try {
      renderCard({
        name: 'gpt-5.5',
        state: 'pending_review',
        reason: 'quick_unconfirmed',
        event_day: '2026-12-10',
      })
      expect(
        screen.getByText(
          '12月10日的快速检测发现了别的模型的迹象，会换一天再测一次，出结果前不下结论。'
        )
      ).toBeInTheDocument()

      cleanup()
      renderCard({ name: 'glm-5', vendor: 'glm' })
      expect(
        screen.getByText('快速检测确认它属于智谱GLM系列，具体型号分辨不了。')
      ).toBeInTheDocument()
    } finally {
      await act(() => i18next.changeLanguage('en'))
      i18next.removeResourceBundle('zhCN', 'translation')
    }
  })

  it('formats a day of another year with its year', async () => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
    i18next.addResourceBundle('fr', 'translation', { Other: 'x' })
    await act(() => i18next.changeLanguage('fr'))
    try {
      renderCard({ last_checked_day: '2025-12-10' })

      expect(screen.getByText('Last checked 10 déc. 2025')).toBeInTheDocument()
    } finally {
      await act(() => i18next.changeLanguage('en'))
      i18next.removeResourceBundle('fr', 'translation')
    }
  })

  it('links the state record only when there is one', async () => {
    const onOpenRecord = vi.fn()
    renderCard(
      {
        basis: 'deep',
        deep: true,
        reason: 'passes_in_window',
        record_index: 42,
      },
      { onOpenRecord }
    )

    await userEvent.click(
      screen.getByRole('button', { name: 'View state record' })
    )

    expect(onOpenRecord).toHaveBeenCalledWith(
      expect.objectContaining({ record_index: 42 })
    )
  })

  it('has no record link without a record', () => {
    renderCard({ basis: 'deep', deep: true, record_index: -1 })

    expect(
      screen.queryByRole('button', { name: 'View state record' })
    ).not.toBeInTheDocument()
  })

  it('offers Details only for a deep result', async () => {
    const onOpenDetails = vi.fn()
    renderCard(
      { basis: 'deep', deep: true, reason: 'passes_in_window' },
      { onOpenDetails }
    )

    await userEvent.click(screen.getByRole('button', { name: 'Details' }))

    expect(onOpenDetails).toHaveBeenCalledTimes(1)
  })

  it('has no Details for a quick result', () => {
    renderCard({ basis: 'quick', deep: true })

    expect(
      screen.queryByRole('button', { name: 'Details' })
    ).not.toBeInTheDocument()
  })

  it('tags every deep-on name with Deep comparison, whatever decided the state', () => {
    renderCard({ basis: 'quick', deep: true })

    expect(screen.getByText('Deep comparison')).toBeInTheDocument()
  })

  it('has no Deep comparison tag when deep comparison is off', () => {
    renderCard({ deep: false })

    expect(screen.queryByText('Deep comparison')).not.toBeInTheDocument()
  })

  it('has no Deep comparison tag on a relay line, whose deep result is never shown', () => {
    renderCard({
      relay: true,
      deep: true,
      state: 'relay',
      reason: '',
      basis: '',
    })

    expect(
      screen.getByText(
        'This line goes through a relay that adds its own instructions, so this page does not show whether it matches the official model.'
      )
    ).toBeInTheDocument()
    expect(screen.queryByText('Deep comparison')).not.toBeInTheDocument()
  })
})

describe('card semantics', () => {
  it('is a focusable article named by the model and placed in the feed', () => {
    render(
      <ModelCard
        item={summary({ name: 'gpt-5.5' })}
        position={3}
        total={40}
        onOpenRecord={vi.fn()}
        onOpenDetails={vi.fn()}
      />
    )
    const card = screen.getByRole('article', { name: 'gpt-5.5' })

    expect(card).toHaveAttribute('tabindex', '0')
    expect(card).toHaveAttribute('aria-posinset', '3')
    expect(card).toHaveAttribute('aria-setsize', '40')
    expect(card).toHaveAccessibleDescription(
      expect.stringContaining('No mismatch found (quick check)')
    )
  })
})
