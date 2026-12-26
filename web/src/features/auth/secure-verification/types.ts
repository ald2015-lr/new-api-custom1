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
import type { AuthBundle } from '@/stores/auth-store'

export type VerificationMethod =
  | '2fa'
  | 'passkey'
  | 'password'
  | 'oauth'
  | 'session'
export type SecurityProofScope =
  | 'channel.key.read'
  | 'passkey.register'
  | 'passkey.delete'
  | '2fa.setup'
  | '2fa.disable'
  | '2fa.backup_codes.regenerate'
  | 'access_token.generate'
  | 'access_token.update'
  | 'access_token.revoke'
  | 'account.binding.bind'
  | 'account.binding.unbind'
  | 'account.password.set'
  | 'account.password.change'
  | 'account.delete'
  | 'admin.user.create'
  | 'admin.user.update'
  | 'admin.user.delete'
  | 'admin.user.manage'
  | 'admin.user.batch'
  | 'admin.user.passkey.reset'
  | 'admin.user.2fa.disable'
  | 'admin.user.binding.clear'
  | 'admin.user.email.update'

/**
 * ManageUser actions that change a user's status, role or login lock and
 * need step-up.
 */
export type AdminUserManageAction =
  | 'disable'
  | 'enable'
  | 'promote'
  | 'demote'
  | 'set_deputy'
  | 'set_admin'
  | 'unlock_login'

/** Batch actions on several users; one proof names every user of the batch. */
export type AdminUserBatchAction = 'enable' | 'disable' | 'delete'

export type VerificationOperation =
  | { scope: 'channel.key.read'; context: { channel_id: number } }
  | {
      scope: 'account.binding.bind'
      context: { provider: string; email?: string; code?: string }
    }
  | { scope: 'account.binding.unbind'; context: { provider_id: number } }
  | {
      scope: 'admin.user.create'
      // admin_role is set only when creating a deputy admin, so a proof for
      // one kind of administrator cannot create the other.
      context: { role: number; admin_role?: 'deputy' }
    }
  | {
      scope:
        | 'admin.user.update'
        | 'admin.user.delete'
        | 'admin.user.passkey.reset'
        | 'admin.user.2fa.disable'
      context: { user_id: number }
    }
  | {
      scope: 'admin.user.manage'
      context: { user_id: number; action: AdminUserManageAction }
    }
  | {
      scope: 'admin.user.batch'
      context: {
        user_ids: number[]
        action: AdminUserBatchAction
        include_linked: boolean
      }
    }
  | {
      scope: 'admin.user.binding.clear'
      context:
        | { user_id: number; binding_type: string }
        | { user_id: number; provider_id: number }
    }
  | {
      scope: 'admin.user.email.update'
      // The exact new address; an empty one removes it.
      context: { user_id: number; email: string }
    }
  | {
      scope: 'access_token.generate'
      context: { scopes: string[]; expires_at: number }
    }
  | {
      scope: 'access_token.update'
      context: { token_id: number; scopes: string[] }
    }
  | {
      scope: 'access_token.revoke'
      context: { token_id: number } | { legacy: true }
    }
  | {
      scope: Exclude<
        SecurityProofScope,
        | 'channel.key.read'
        | 'account.binding.bind'
        | 'account.binding.unbind'
        | 'access_token.generate'
        | 'access_token.update'
        | 'access_token.revoke'
        | `admin.user.${string}`
      >
      context?: Record<string, never>
    }

export interface SecurityProof {
  proof_token: string
  expires_at: number
  method: VerificationMethod
  scope: SecurityProofScope
}

export interface VerificationRequirements {
  scope: SecurityProofScope | 'auth.login'
  methods: { method: VerificationMethod; available: boolean; reason?: string }[]
  oauth_providers: { slug: string; name: string }[]
  password_encryption_enabled: boolean
  /**
   * How long the verification covers further operations on users and channel
   * keys: the full time for a new one, what is left of it for a recent one.
   * Absent when it covers this operation only.
   */
  remember_minutes?: number
}

export type VerificationInput =
  | { method: '2fa'; code: string }
  | { method: 'password'; password: string }
  | { method: 'passkey'; rpID?: string }
  | { method: 'oauth'; provider: string }
  | { method: 'session' }

export type RequestVerificationOptions = VerificationOperation & {
  title?: string
  description?: string
}

/** What the site accepts as an address; only the rules that are on. */
export interface AccountEmailRules {
  /** The only domains accepted */
  domains?: string[]
  /** qq.com addresses take the QQ number, not an English alias */
  qq_number?: boolean
  /** No dot or plus sign before the @ */
  no_alias?: boolean
}

/** A code mailed to the account's address, asked for on every sign-in. */
export interface LoginEmailOption {
  method: 'email'
  available: boolean
  /** The masked address the code goes to; absent with `email_required`. */
  email?: string
  /** The user has to type an address now, `email_rules` says which. */
  email_required?: boolean
  /**
   * The site refuses the address the account has. A code to it comes first,
   * then (with `email_required`) another address replaces it.
   */
  email_change_required?: boolean
  email_change_reason?: 'qq_number' | 'not_allowed'
  email_rules?: AccountEmailRules
}

export interface LoginChallenge {
  require_verification: true
  flow_token: string
  expires_at: number
  methods: (VerificationRequirements['methods'][number] | LoginEmailOption)[]
}

export interface RequestLoginVerificationOptions {
  scope: 'auth.login'
  challenge: LoginChallenge
  title?: string
  description?: string
}

export type VerificationRequest =
  | RequestVerificationOptions
  | RequestLoginVerificationOptions
export type LoginResult = AuthBundle | LoginChallenge

export type SecureVerificationState =
  | { phase: 'idle' }
  | { phase: 'loading'; request: VerificationRequest }
  | { phase: 'error'; request: VerificationRequest; error: string }
  | {
      phase: 'ready' | 'verifying'
      request: VerificationRequest
      requirements: VerificationRequirements
      input: VerificationInput | null
      error?: string
    }
