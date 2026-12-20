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
import { fireEvent, render, screen } from '@testing-library/react'
import { useState, type ComponentProps, type ReactNode } from 'react'
import { describe, expect, it } from 'vitest'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { getOperationsSectionContent } from '../../operations/section-registry'
import type { OperationsSettings } from '../../types'
import { MonitoringSettingsSection } from '../monitoring-settings-section'

type MonitoringValues = ComponentProps<
  typeof MonitoringSettingsSection
>['defaultValues']

const RETENTION_HINT =
  'Finer buckets store more rows. Set a retention period, for example 30 days.'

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
  })
})
