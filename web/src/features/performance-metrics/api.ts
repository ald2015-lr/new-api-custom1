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
import { api } from '@/lib/api'
import { getForVisitors } from '@/lib/visitor-request'

import type {
  PerformanceMetricsData,
  PerfProbeResponse,
  PerfSummaryAllData,
} from './types'

export async function getDashboardPerfMetricsSummary(
  hours = 24
): Promise<PerfSummaryAllData> {
  const res = await api.get<PerfSummaryAllData>(
    '/api/data/perf-metrics/summary',
    {
      params: { hours },
    }
  )
  return res.data
}

/**
 * The model square's summary: every model over the status window, one
 * request for every page of the square. Its query already shares one request;
 * a read after a probe must not join a request sent before the probe
 * recorded, so identical requests are not merged here.
 */
export async function getPerfMetricsSummary(
  hours = 24
): Promise<PerfSummaryAllData> {
  return getForVisitors<PerfSummaryAllData>('/api/perf-metrics/summary', {
    params: { hours },
    disableDuplicate: true,
    askAgainWhenSlow: true,
  })
}

/** A model's drawer metrics; not merged with an identical request, as above. */
export async function getPerfMetrics(
  modelName: string,
  hours = 24
): Promise<PerformanceMetricsData> {
  const res = await api.get<PerformanceMetricsData>('/api/perf-metrics', {
    params: {
      model: modelName,
      hours,
    },
    disableDuplicate: true,
    askAgainWhenSlow: true,
  })
  return res.data
}

/**
 * Sends one real test request to each enabled channel of the model (at most
 * 10) and records the outcomes in its status. Administrators holding
 * channel:operate only.
 */
export async function probePerfModel(
  model: string
): Promise<PerfProbeResponse> {
  const res = await api.post<PerfProbeResponse>('/api/perf-metrics/probe', {
    model,
  })
  return res.data
}
