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
export type PerformanceSummary = {
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
}

export type PerformanceSeriesPoint = {
  ts: number
  avg_ttft_ms: number
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
}

export type PerformanceGroup = {
  group: string
  avg_ttft_ms: number
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
  series: PerformanceSeriesPoint[]
}

export type PerformanceMetricsData = {
  success: boolean
  message?: string
  data: {
    summary?: PerformanceSummary | null
    series?: PerformanceSeriesPoint[]
    window_start?: number
    window_end?: number
    model_name: string
    series_schema?: string
    groups: PerformanceGroup[]
    /** Size of one series point in seconds (60, 300 or 3600); older servers omit it. */
    bucket_seconds?: number
    /** See PerfSummaryAllData. */
    idle_status_color?: IdleStatusColor
  }
}

/** The colour of the status bars' periods without requests. */
export type IdleStatusColor = 'green' | 'gray'

export type SuccessRatePoint = { ts: number; success_rate: number }

export type PerfModelSummary = {
  model_name: string
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
  recent_success_series?: SuccessRatePoint[]
  request_count?: number
}

export type PerfSummaryAllData = {
  success: boolean
  message?: string
  data: {
    summary?: PerformanceSummary | null
    window_start?: number
    window_end?: number
    models: PerfModelSummary[]
    recent_success_series?: Record<string, SuccessRatePoint[]>
    /** The configured bucket size in seconds (60, 300 or 3600); older servers omit it. */
    bucket_seconds?: number
    /** Hours the status series cover (1–168); older servers omit it. */
    status_window_hours?: number
    /**
     * Seconds one status point covers, a whole number of buckets; every point
     * starts at a multiple of it. Older servers omit it.
     */
    status_point_seconds?: number
    /** Status points the window holds (at most 72); older servers omit it. */
    status_point_count?: number
    /**
     * The colour of the periods without requests. Omitted while the server
     * collects no metrics, and by older servers.
     */
    idle_status_color?: IdleStatusColor
    /**
     * The database takes model names that differ only in case or trailing
     * spaces for one name: `models` lists the spellings it stored, and any
     * other spelling has the numbers of the one it equals that way.
     */
    model_names_ignore_case?: boolean
  }
}

/** The outcome of one channel in a one-click probe, in test order. */
export type PerfProbeResult = {
  channel_id: number
  channel_name: string
  success: boolean
  /** 0 when the test did not run or timed out. */
  latency_ms: number
  /** English or raw upstream text; empty on success. */
  message: string
  /** Locale key of `message` when the server wrote one itself. */
  message_key?: string
  message_params?: Record<string, unknown>
  /** Whether the test counted in the model's status. */
  recorded: boolean
  /**
   * How the status counts it: true also for a failed test whose upstream
   * answered with a rejection such as a 400. Missing from older servers.
   */
  counts_as_success?: boolean
}

export type PerfProbeResponse = {
  success: boolean
  message?: string
  message_key?: string
  message_params?: Record<string, unknown>
  data?: {
    model: string
    results: PerfProbeResult[]
    /** Enabled channels over the limit of one probe, not tested. */
    skipped_channels: number
  }
}
