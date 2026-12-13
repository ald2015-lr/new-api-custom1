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
import type { SetupStatus, SetupStep } from '../types'

// Server-side fix texts of the Setup and Vendor keys tabs (spec 9.2). The
// commands are shown in copyable blocks and are not translated.

export const DATA_KEY_FIX =
  'The data key is not set. On every server, add a line to deploy/.env: FINGERPRINT_DATA_KEY=<64 characters from: openssl rand -hex 32>. Make sure docker-compose.yml has the line - FINGERPRINT_DATA_KEY=${FINGERPRINT_DATA_KEY:-} under environment, then run docker compose up -d. Use the same value on every server and never change it afterwards.'

const DATA_KEY_FORMAT_FIX =
  'FINGERPRINT_DATA_KEY has the wrong format: it must be the 64 hex characters that openssl rand -hex 32 prints.'

export const LOG_KEYS_FIX =
  'The log key files are missing. In the deploy folder of one server run the command below, then uncomment the line # - ./fingerprint-keys:/run/fingerprint-keys:ro in docker-compose.yml, add the two lines below to deploy/.env, copy the fingerprint-keys folder to every server and run docker compose up -d on each.'

export const DATA_KEY_COMMANDS = [
  'openssl rand -hex 32',
  '- FINGERPRINT_DATA_KEY=${FINGERPRINT_DATA_KEY:-}',
] as const

export const LOG_KEY_ENV_LINES =
  'FINGERPRINT_LOG_SIGNING_KEY_FILE=/run/fingerprint-keys/log-signing.key\nFINGERPRINT_ANCHOR_KEY_FILE=/run/fingerprint-keys/anchor-signing.pem'

/** The server's error for a data key that is set but malformed. */
const DATA_KEY_INVALID =
  'FINGERPRINT_DATA_KEY must be 32 bytes encoded as base64 or hex'

/** The fix text for this node's data-key error. */
export function dataKeyFix(status: SetupStatus) {
  return status.data_key.error?.key === DATA_KEY_INVALID
    ? DATA_KEY_FORMAT_FIX
    : DATA_KEY_FIX
}

/**
 * The transparency log's origin host from a base URL: lower-cased, with its
 * port only when it is not 443 (DEPLOY.md: keygen --origin); '' when the
 * URL cannot be read.
 */
export function logOriginHost(baseUrl: string) {
  try {
    const url = new URL(baseUrl)
    const host = url.hostname.toLowerCase()
    return url.port && url.port !== '443' ? `${host}:${url.port}` : host
  } catch {
    return ''
  }
}

/** The keygen command for the log key files of host. */
export function keygenCommand(host: string) {
  return `docker compose run --rm --no-deps --entrypoint /new-api -v "$PWD/fingerprint-keys:/out" new-api fingerprint keygen --origin ${host}/fingerprint-log --out /out --seal`
}

/** A neutral audit-account name: "u" and 7 lowercase letters or digits. */
export function randomAuditUsername(
  random: (n: number) => number = cryptoRandom
) {
  const alphabet = 'abcdefghijklmnopqrstuvwxyz0123456789'
  let name = 'u'
  for (let i = 0; i < 7; i++) name += alphabet[random(alphabet.length)]
  return name
}

function cryptoRandom(n: number) {
  const values = new Uint32Array(1)
  crypto.getRandomValues(values)
  return values[0] % n
}

export type StepState = 'done' | 'todo' | 'blocked'

/**
 * The quick track of the Setup tab: everything the default quick checks
 * need, budgets included, ending with the master switch and the daily
 * quick checks.
 */
export const QUICK_TAB_STEPS = [
  'data_key',
  'e2e_base_url',
  'audit_account',
  'fund_account',
  'budgets',
  'enable',
  'quick_daily',
] as const

/**
 * The deep track: only names with deep comparison on need it. The log is
 * last: the server initializes it only while audits are on.
 */
export const DEEP_TAB_STEPS = [
  'vendor_keys',
  'method',
  'log_keys',
  'log_init',
] as const

export const SETUP_TAB_STEPS = [...QUICK_TAB_STEPS, ...DEEP_TAB_STEPS] as const

export type SetupTabStep = (typeof SETUP_TAB_STEPS)[number]

/** Whether the setup status shows a step as done, still to do, or blocked by an earlier one. */
export function stepState(status: SetupStatus, step: SetupTabStep): StepState {
  switch (step) {
    case 'data_key':
      return status.data_key.ok ? 'done' : 'todo'
    case 'e2e_base_url':
      return status.e2e.valid || status.e2e.lab_override ? 'done' : 'todo'
    case 'audit_account':
      return status.audit_account.exists ? 'done' : 'todo'
    case 'fund_account':
      if (!status.audit_account.exists) return 'blocked'
      return status.audit_account.quota > 0 ? 'done' : 'todo'
    case 'vendor_keys':
      if (!status.data_key.ok) return 'blocked'
      // References with their own key or channel are a source too, as the
      // server counts them.
      return status.have_source === true ||
        Object.values(status.vendor_keys).some(Boolean)
        ? 'done'
        : 'todo'
    case 'budgets':
      return 'done'
    case 'method':
      return status.method.active_version !== '' &&
        status.method.has_audit_suite &&
        !status.method.settings_changed
        ? 'done'
        : 'todo'
    case 'log_keys':
      if (!status.data_key.ok) return 'blocked'
      return status.log_keys.signer_ok && status.log_keys.anchor_ok
        ? 'done'
        : 'todo'
    case 'log_init':
      // The server initializes the log only while audits are on.
      if (status.log.initialized) return 'done'
      return status.log_keys.signer_ok &&
        status.log_keys.anchor_ok &&
        status.enabled
        ? 'todo'
        : 'blocked'
    case 'enable':
      return status.enabled ? 'done' : 'todo'
    case 'quick_daily':
      return status.quick_check_enabled ? 'done' : 'todo'
  }
}

/** How many steps of a track are not done. */
export function stepsLeft(status: SetupStatus, track: 'quick' | 'deep') {
  const steps: readonly SetupTabStep[] =
    track === 'quick' ? QUICK_TAB_STEPS : DEEP_TAB_STEPS
  return steps.filter((step) => stepState(status, step) !== 'done').length
}

/** Whether step is the server's next step (the one to highlight). */
export function isNextStep(status: SetupStatus, step: SetupTabStep) {
  return (status.next_step as SetupStep) === step
}
