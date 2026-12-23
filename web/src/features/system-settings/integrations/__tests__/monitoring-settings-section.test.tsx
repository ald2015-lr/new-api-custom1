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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState, type ComponentProps, type ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { getOperationsSectionContent } from '../../operations/section-registry'
import type { OperationsSettings } from '../../types'
import { MonitoringSettingsSection } from '../monitoring-settings-section'

type MonitoringValues = ComponentProps<
  typeof MonitoringSettingsSection
>['defaultValues']

const RETENTION_HINT =
  'Finer buckets store more rows. Set a retention period, for example 30 days.'
const STATUS_WINDOW = 'Status bar time range (hours)'
const STATUS_WINDOW_ERROR =
  'Status bar time range must be an integer between 1 and 168 hours'
const IDLE_GRAY = 'Show periods without requests in gray'

beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, message: '' },
  })
})

afterEach(() => {
  vi.restoreAllMocks()
})

function Fixture(props: { children: ReactNode }) {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      {props.children}
    </SettingsPageProvider>
  )
}

function renderSection(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Fixture>{children}</Fixture>
    </QueryClientProvider>
  )
}

function values(
  bucket: MonitoringValues['perf_metrics_setting.bucket_time'],
  retentionDays: number
): MonitoringValues {
  return {
    'perf_metrics_setting.enabled': true,
    'perf_metrics_setting.flush_interval': 1,
    'perf_metrics_setting.bucket_time': bucket,
    'perf_metrics_setting.retention_days': retentionDays,
    'perf_metrics_setting.status_window_hours': 6,
    'perf_metrics_setting.idle_status_gray': false,
  }
}

describe('model performance metrics settings', () => {
  it.each([
    { bucket: 'minute', retention: 0, hint: true },
    { bucket: '5min', retention: 0, hint: true },
    { bucket: 'hour', retention: 0, hint: false },
    { bucket: '5min', retention: 30, hint: false },
  ] as const)(
    'suggests a retention period for $bucket buckets kept $retention days: $hint',
    (testCase) => {
      renderSection(
        <MonitoringSettingsSection
          defaultValues={values(testCase.bucket, testCase.retention)}
        />
      )

      if (testCase.hint) {
        expect(screen.getByText(RETENTION_HINT)).toBeVisible()
      } else {
        expect(screen.queryByText(RETENTION_HINT)).not.toBeInTheDocument()
      }
    }
  )

  it('suggests a retention period as soon as it is set to 0', () => {
    renderSection(
      <MonitoringSettingsSection defaultValues={values('5min', 30)} />
    )
    const retention = screen.getByRole('spinbutton', { name: 'Retention days' })

    // The field ignores the empty value of a cleared number input, so the
    // new value is entered in one change.
    fireEvent.change(retention, { target: { value: '0' } })

    expect(screen.getByText(RETENTION_HINT)).toBeVisible()
  })

  it('shows 5-minute buckets flushed every minute when the server sends no value', () => {
    renderSection(
      getOperationsSectionContent(
        'alerts',
        {} as OperationsSettings,
        null,
        null
      )
    )

    expect(
      screen.getByRole('spinbutton', { name: 'Flush interval (minutes)' })
    ).toHaveValue(1)
    expect(
      screen.getByRole('combobox', { name: 'Aggregation bucket' })
    ).toHaveTextContent('5 minutes')
    expect(screen.getByText(RETENTION_HINT)).toBeVisible()
    expect(screen.getByRole('spinbutton', { name: STATUS_WINDOW })).toHaveValue(
      6
    )
    expect(screen.getByRole('switch', { name: IDLE_GRAY })).not.toBeChecked()
  })

  it('saves a new status bar time range under its option key', async () => {
    renderSection(
      <MonitoringSettingsSection defaultValues={values('5min', 30)} />
    )

    fireEvent.change(screen.getByRole('spinbutton', { name: STATUS_WINDOW }), {
      target: { value: '24' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/api/option/', {
        key: 'perf_metrics_setting.status_window_hours',
        value: 24,
      })
    )
    expect(api.put).toHaveBeenCalledTimes(1)
  })

  it.each([0, 169])(
    'refuses a status bar time range of %i hours and saves nothing',
    async (hours) => {
      renderSection(
        <MonitoringSettingsSection defaultValues={values('5min', 30)} />
      )
      const input = screen.getByRole('spinbutton', { name: STATUS_WINDOW })

      fireEvent.change(input, { target: { value: String(hours) } })
      fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

      expect(await screen.findByText(STATUS_WINDOW_ERROR)).toBeVisible()
      expect(input).toHaveAttribute('aria-invalid', 'true')
      expect(api.put).not.toHaveBeenCalled()
    }
  )

  it('saves the gray switch under its option key', async () => {
    renderSection(
      <MonitoringSettingsSection defaultValues={values('5min', 30)} />
    )

    fireEvent.click(screen.getByRole('switch', { name: IDLE_GRAY }))
    fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/api/option/', {
        key: 'perf_metrics_setting.idle_status_gray',
        value: true,
      })
    )
    expect(api.put).toHaveBeenCalledTimes(1)
  })

  it('disables the status bar settings while metrics are off', () => {
    renderSection(
      <MonitoringSettingsSection
        defaultValues={{
          ...values('5min', 30),
          'perf_metrics_setting.enabled': false,
        }}
      />
    )

    expect(
      screen.getByRole('spinbutton', { name: STATUS_WINDOW })
    ).toBeDisabled()
    expect(screen.getByRole('switch', { name: IDLE_GRAY })).toHaveAttribute(
      'aria-disabled',
      'true'
    )
  })
})
