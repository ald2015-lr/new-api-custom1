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
export type SystemOption = {
  key: string
  value: string
}

export type SystemOptionKey = string

export type SystemOptionsResponse = {
  success: boolean
  message: string
  data: SystemOption[]
  channel_monitor?: {
    node_name?: string
    auto_test_channel_enabled: boolean
    auto_test_channel_minutes: number
    channel_recovery_minutes: number
    channel_test_mode: string
    channel_test_concurrency: number
    enabled_by?: string
    interval_by?: string
  }
}

export type UpdateOptionRequest = {
  key: string
  value: string | boolean | number
}

/**
 * A test email with a code, which the server sends before it saves settings that
 * sign-ins with an email code depend on.
 */
export type MailTest = {
  flow_token: string
  email: string
  expires_at: number
}

export type MailTestConfirmation = {
  flow_token: string
  code: string
}

export type UpdateOptionResponse = {
  success: boolean
  message: string
}

export type PublishNoticePopupResponse = UpdateOptionResponse & {
  data: { revision: number; published_at: number; version: string }
}

export type UploadNoticeImageResponse = UpdateOptionResponse & {
  data: {
    url: string
    hash: string
    mime_type: string
    size: number
    width: number
    height: number
  }
}

export interface PasskeyDomainChange {
  rp_id: string
  legacy_rp_ids: string
  origins: string
  previous_rp_id: string
  effective_rp_id: string
  removed_rp_ids: string[]
  affected_credentials: number
  unknown_credentials: number
  confirmation_required: boolean
  removal_confirmation: string
}

export interface UpdatePasskeyDomainsRequest {
  rp_id: string
  legacy_rp_ids: string
  origins: string
  preview: boolean
  removal_confirmation?: string
}

export interface UpdatePasskeyDomainsResponse extends UpdateOptionResponse {
  code?: string
  data: PasskeyDomainChange
}

export type ConfirmPaymentComplianceResponse = {
  success: boolean
  message: string
  data?: {
    confirmed: boolean
    terms_version: string
    confirmed_at: number
    confirmed_by: number
  }
}

export type SystemTaskStatus = 'pending' | 'running' | 'succeeded' | 'failed'

export type SystemTask<
  TPayload = Record<string, unknown>,
  TState = Record<string, unknown>,
  TResult = Record<string, unknown>,
> = {
  id: number
  task_id: string
  type: string
  status: SystemTaskStatus
  active_key?: string
  payload?: TPayload
  state?: TState
  result?: TResult
  error?: string
  locked_by?: string
  locked_until?: number
  created_at: number
  updated_at: number
}

export type LogCleanupTaskPayload = {
  target_timestamp: number
  batch_size: number
}

export type LogCleanupTaskState = {
  total: number
  processed: number
  progress: number
  remaining: number
}

export type LogCleanupTaskResult = {
  deleted_count: number
}

export type LogCleanupTask = SystemTask<
  LogCleanupTaskPayload,
  LogCleanupTaskState,
  LogCleanupTaskResult
>

export type SystemTaskResponse<TTask = SystemTask | null> = {
  success: boolean
  message: string
  data?: TTask
}

export type SystemTaskListResponse = {
  success: boolean
  message: string
  data?: SystemTask[]
  total: number
}

export type SystemTaskFilters = {
  type?: string
  status?: SystemTaskStatus | ''
  scope?: 'active' | 'history'
  offset?: number
}

export type SiteSettings = {
  Notice: string
  /** Show the System Notice as a forced popup (switch only; publishing turns it on) */
  'console_setting.notice_popup_enabled': boolean
  /** Set only by publishing the popup; 0 means never published */
  'console_setting.notice_popup_revision': number
  /** Unix seconds of the last popup publish */
  'console_setting.notice_popup_published_at': number
  /** What the live popup shows: '' the System Notice, 'announcement' a published announcement */
  'console_setting.notice_popup_source': string
  /** Show the banner notice under the header of every page */
  'console_setting.banner_enabled': boolean
  /** The banner notice, plain text of at most 500 characters */
  'console_setting.banner_content': string
  SystemName: string
  Logo: string
  Footer: string
  About: string
  HomePageContent: string
  ServerAddress: string
  TaskPublicAddress: string
  'general_setting.docs_link': string
  'legal.user_agreement': string
  'legal.privacy_policy': string
  HeaderNavModules: string
  SidebarModulesAdmin: string
}

export type AuthSettings = {
  /** Keep users signed in after restarts; the server reads it at its next start */
  KeepLoginAcrossRestartEnabled: boolean
  /** Read-only: 'env' | 'database' | 'random' — where this server run's login signing key came from; '' if unknown */
  KeepLoginAcrossRestartSource: string
  PasswordLoginEnabled: boolean
  PasswordRegisterEnabled: boolean
  EmailVerificationEnabled: boolean
  RegisterEnabled: boolean
  EmailDomainRestrictionEnabled: boolean
  EmailAliasRestrictionEnabled: boolean
  EmailQQNumericOnlyEnabled: boolean
  EmailDomainWhitelist: string
  ServerAddress: string
  GitHubOAuthEnabled: boolean
  GitHubClientId: string
  GitHubClientSecret: string
  'discord.enabled': boolean
  'discord.client_id': string
  'discord.client_secret': string
  'oidc.enabled': boolean
  'oidc.display_name': string
  'oidc.client_id': string
  'oidc.client_secret': string
  'oidc.well_known': string
  'oidc.authorization_endpoint': string
  'oidc.token_endpoint': string
  'oidc.user_info_endpoint': string
  TelegramOAuthEnabled: boolean
  'telegram.client_id': string
  'telegram.client_secret': string
  TelegramBotToken: string
  TelegramBotName: string
  LinuxDOOAuthEnabled: boolean
  LinuxDOClientId: string
  LinuxDOClientSecret: string
  LinuxDOMinimumTrustLevel: string
  WeChatAuthEnabled: boolean
  WeChatServerAddress: string
  WeChatServerToken: string
  WeChatAccountQRCodeImageURL: string
  TurnstileCheckEnabled: boolean
  TurnstileSiteKey: string
  TurnstileSecretKey: string
  RegisterCaptchaEnabled: boolean
  RegisterIPRateLimitEnabled: boolean
  RegisterIPRateLimitNum: number
  RegisterIPRateLimitMinutes: number
  PasswordResetCaptchaEnabled: boolean
  PasswordResetEmailLimitEnabled: boolean
  /** Seconds between two reset emails to one address */
  PasswordResetEmailCooldownSeconds: number
  /** Reset emails per address in a rolling 24 hours */
  PasswordResetEmailDailyMax: number
  /** Minutes a reset link works after it is sent */
  PasswordResetLinkValidMinutes: number
  LoginCaptchaEnabled: boolean
  LoginLockoutEnabled: boolean
  LoginLockoutMaxFailures: number
  /** Lock duration, also the window in which failures are counted */
  LoginLockoutMinutes: number
  /** Every sign-in without a second factor needs a mailed code */
  LoginEmailCodeEnabled: boolean
  /** How long a browser needs no new code after a right one, 0 for never */
  LoginEmailCodeTrustMinutes: number
  InviteAbuseBanEnabled: boolean
  InviteAbuseBanThreshold: number
  /** Raw quota of used redemption codes that counts as a recharge */
  InviteAbuseBanMinRedeemQuota: number
  InviteAbuseBanExemptPaidInviter: boolean
  'passkey.enabled': boolean
  'passkey.rp_display_name': string
  'passkey.rp_id': string
  'passkey.legacy_rp_ids': string
  'passkey.origins': string
  'passkey.allow_insecure_origin': boolean
  'passkey.user_verification': 'required' | 'preferred' | 'discouraged'
  'passkey.attachment_preference': '' | 'platform' | 'cross-platform'
}

/** GET /api/option/client_ip: how the server resolves the admin's address */
export type ClientIpDiagnostics = {
  ip: string
  trusted_proxies_configured: boolean
  /** TRUSTED_PROXIES trusts any address (such as 0.0.0.0/0), so clients can forge theirs */
  trusted_proxies_catch_all: boolean
}

export type InviteAbusePreviewParams = {
  threshold: number
  min_redeem_quota: number
  /** Whether inviters with a qualifying recharge of their own are exempt */
  exempt_paid_inviter: boolean
}

/** An inviter the invite abuse rule would disable */
export type InviteAbusePreviewItem = {
  id: number
  username: string
  display_name: string
  status: number
  invite_count: number
  invitees_to_disable: number
}

/** GET /api/user/invite_abuse/preview */
export type InviteAbusePreview = {
  threshold: number
  min_redeem_quota: number
  /** The exemption the preview applied; older servers leave it out */
  exempt_paid_inviter?: boolean
  abusive_inviters: number
  inviters_to_disable: number
  invitees_to_disable: number
  /** The most invites first, at most 100 */
  items: InviteAbusePreviewItem[]
  truncated: boolean
}

export type InviteAbusePreviewResponse = {
  success: boolean
  message: string
  data?: InviteAbusePreview
}

export type ContentSettings = {
  'console_setting.api_info': string
  'console_setting.announcements': string
  'console_setting.faq': string
  'console_setting.uptime_kuma_groups': string
  'console_setting.api_info_enabled': boolean
  'console_setting.announcements_enabled': boolean
  'console_setting.faq_enabled': boolean
  'console_setting.uptime_kuma_enabled': boolean
  /** Maximum characters per announcement (1–20000; anything else means 2000) */
  'console_setting.announcement_max_length': number
  'console_setting.notice_popup_enabled': boolean
  'console_setting.notice_popup_revision': number
  'console_setting.notice_popup_published_at': number
  'console_setting.notice_popup_source': string
  /** The announcement text as it was when published as the popup */
  'console_setting.notice_popup_content': string
  /** The id of the announcement the popup was published from, 0 otherwise */
  'console_setting.notice_popup_announcement_id': number
  DataExportEnabled: boolean
  DataExportDefaultTime: string
  DataExportInterval: number
  Chats: string
  DrawingEnabled: boolean
  MjNotifyEnabled: boolean
  MjAccountFilterEnabled: boolean
  MjForwardUrlEnabled: boolean
  MjModeClearEnabled: boolean
  MjActionCheckSuccessEnabled: boolean
}

export type ModelSettings = {
  'global.pass_through_request_enabled': boolean
  'global.thinking_model_blacklist': string
  'global.chat_completions_to_responses_policy': string
  'general_setting.ping_interval_enabled': boolean
  'general_setting.ping_interval_seconds': number
  'general_setting.non_stream_ping_enabled': boolean
  'gemini.safety_settings': string
  'gemini.version_settings': string
  'gemini.supported_imagine_models': string
  'gemini.thinking_adapter_enabled': boolean
  'gemini.thinking_adapter_budget_tokens_percentage': number
  'gemini.function_call_thought_signature_enabled': boolean
  'gemini.remove_function_response_id_enabled': boolean
  'claude.model_headers_settings': string
  'claude.default_max_tokens': string
  'claude.thinking_adapter_enabled': boolean
  'claude.thinking_adapter_budget_tokens_percentage': number
  'grok.violation_deduction_enabled': boolean
  'grok.violation_deduction_amount': number
  'model_square_setting.variant_grouping_enabled': boolean
  'model_square_setting.version_spelling_fold_enabled': boolean
  'model_square_setting.snapshot_fold_enabled': boolean
  'model_square_setting.variant_rules': string
  'model_square_setting.family_bases': string
  'model_square_setting.show_group_filter': boolean
  'model_square_setting.show_vendor_filter': boolean
  'model_square_setting.show_tag_filter': boolean
  'model_square_setting.show_quota_type_filter': boolean
  'model_square_setting.show_endpoint_type_filter': boolean
  ModelPrice: string
  ModelRatio: string
  CacheRatio: string
  CreateCacheRatio: string
  CompletionRatio: string
  ImageRatio: string
  AudioRatio: string
  AudioCompletionRatio: string
  ExposeRatioEnabled: boolean
  'billing_setting.billing_mode': string
  'billing_setting.billing_expr': string
  'billing_setting.plugin_billing_expr': string
  'tool_price_setting.prices': string
  TopupGroupRatio: string
  GroupRatio: string
  UserUsableGroups: string
  GroupGroupRatio: string
  AutoGroups: string
  MaxTokenAutoGroups: number
  DefaultUseAutoGroup: boolean
  'group_ratio_setting.group_special_usable_group': string
  'model_deployment.ionet.api_key': string
  'model_deployment.ionet.enabled': boolean
}

export type BillingSettings = {
  QuotaForNewUser: number
  QuotaForInviter: number
  QuotaForInvitee: number
  InviteRechargeThresholdQuota: number
  InviteRewardExpireDays: number
  InviteRewardExpireOnlyWhenUnused: boolean
  InviteCommissionPercent: number
  InviteCommissionCapQuota: number
  InviteCommissionCapScope: 'recharge' | 'invitee' | 'inviter'
  /** Unix time; users who signed up before it pay no commission; 0 = all pay */
  InviteCommissionSince: number
  TopUpLink: string
  'quota_setting.enable_free_model_pre_consume': boolean
  'quota_setting.trust_quota_usd': number
  'quota_setting.pre_consume_multiplier': number
  'quota_setting.enable_subscription_balance_pay': boolean
  QuotaPerUnit: number
  USDExchangeRate: number
  'general_setting.quota_display_type': string
  'general_setting.custom_currency_symbol': string
  'general_setting.custom_currency_exchange_rate': number
  DisplayInCurrencyEnabled: boolean
  DisplayTokenStatEnabled: boolean
  ModelPrice: string
  ModelRatio: string
  CacheRatio: string
  CreateCacheRatio: string
  CompletionRatio: string
  ImageRatio: string
  AudioRatio: string
  AudioCompletionRatio: string
  ExposeRatioEnabled: boolean
  'billing_setting.billing_mode': string
  'billing_setting.billing_expr': string
  'billing_setting.plugin_billing_expr': string
  'tool_price_setting.prices': string
  /** JSON string of the NovelAI price table, prices in USD. */
  novelai_pricing: string
  TopupGroupRatio: string
  GroupRatio: string
  UserUsableGroups: string
  GroupGroupRatio: string
  AutoGroups: string
  MaxTokenAutoGroups: number
  DefaultUseAutoGroup: boolean
  'group_ratio_setting.group_special_usable_group': string
  'group_access_setting.rules': string
  'group_access_setting.count_redemption': boolean
  'group_billing_setting.free_groups': string
  'empty_refund_setting.enabled': boolean
  /** How many days back a user can search, 1 to 90 */
  'empty_refund_setting.max_days': number
  /** Quota per user and Beijing day */
  'empty_refund_setting.daily_limit_quota': number
  /** Unix time; earlier requests are never refunded; 0 = not set yet */
  'empty_refund_setting.start_time': number
  'empty_refund_setting.refund_refused': boolean
  'empty_refund_setting.refund_aborted': boolean
  'empty_refund_setting.aborted_wait_seconds': number
  /** One part of a model name per line */
  'empty_refund_setting.excluded_models': string
  PayAddress: string
  EpayId: string
  EpayKey: string
  Price: number
  MinTopUp: number
  CustomCallbackAddress: string
  PayMethods: string
  'payment_setting.amount_options': string
  'payment_setting.amount_discount': string
  'payment_setting.order_price_minutes': number
  /** JSON array of top-up promotions */
  'payment_setting.topup_promotions': string
  'payment_setting.epay_sign_type': string
  'payment_setting.epay_auto_check': boolean
  'payment_setting.epay_merchant_private_key': string
  'payment_setting.epay_platform_public_key': string
  'payment_setting.compliance_confirmed': boolean
  'payment_setting.compliance_terms_version': string
  'payment_setting.compliance_confirmed_at': number
  'payment_setting.compliance_confirmed_by': number
  'payment_setting.compliance_confirmed_ip': string
  StripeApiSecret: string
  StripeWebhookSecret: string
  StripePriceId: string
  StripeUnitPrice: number
  StripeMinTopUp: number
  StripePromotionCodesEnabled: boolean
  CreemApiKey: string
  CreemWebhookSecret: string
  CreemTestMode: boolean
  CreemProducts: string
  WaffoEnabled: boolean
  WaffoApiKey: string
  WaffoPrivateKey: string
  WaffoPublicCert: string
  WaffoSandboxPublicCert: string
  WaffoSandboxApiKey: string
  WaffoSandboxPrivateKey: string
  WaffoSandbox: boolean
  WaffoMerchantId: string
  WaffoCurrency: string
  WaffoUnitPrice: number
  WaffoMinTopUp: number
  WaffoNotifyUrl: string
  WaffoReturnUrl: string
  WaffoPayMethods: string
  WaffoPancakeMerchantID: string
  WaffoPancakePrivateKey: string
  WaffoPancakeReturnURL: string
  // Bound by the operator through the catalog flow in the admin Pancake
  // section (saved via /api/option/waffo-pancake/save).
  WaffoPancakeStoreID: string
  WaffoPancakeProductID: string
  WaffoPancakeMinTopUp: number
  WaffoPancakeFeePassThrough: boolean
  WaffoPancakeFeeRate: number
  WaffoPancakeFeeFixed: number
  'checkin_setting.enabled': boolean
  'checkin_setting.min_quota': number
  'checkin_setting.max_quota': number
  'checkin_setting.paid_threshold_quota': number
  'checkin_setting.paid_multiplier': number
  'checkin_setting.free_expire_days': number
  'checkin_setting.paid_expire_days': number
  'checkin_setting.expire_only_when_unused': boolean
}

export type OperationsSettings = {
  DefaultCollapseSidebar: boolean
  DemoSiteEnabled: boolean
  SelfUseModeEnabled: boolean
  QuotaRemindEnabled: boolean
  QuotaRemindThreshold: string
  EmailProvider: 'smtp' | 'resend'
  ResendApiKey: string
  ResendKeyConfigured: boolean
  ResendFrom: string
  SMTPServer: string
  SMTPPort: string
  SMTPAccount: string
  SMTPFrom: string
  SMTPToken: string
  SMTPSSLEnabled: boolean
  SMTPStartTLSEnabled: boolean
  SMTPInsecureSkipVerify: boolean
  SMTPForceAuthLogin: boolean
  WorkerUrl: string
  WorkerValidKey: string
  WorkerAllowHttpImageRequestEnabled: boolean
  LogConsumeEnabled: boolean
  LogResponseModelEnabled: boolean
  UserIpRecordEnabled: boolean
  UserIpRecordDays: number
  'log_setting.user_export_enabled': boolean
  'log_setting.max_range_days': number
  'log_setting.reject_texts': string
  'system_task_setting.retention_days': number
  'performance_setting.disk_cache_enabled': boolean
  'performance_setting.disk_cache_threshold_mb': number
  'performance_setting.disk_cache_max_size_mb': number
  'performance_setting.disk_cache_path': string
  'performance_setting.monitor_enabled': boolean
  'performance_setting.monitor_cpu_threshold': number
  'performance_setting.monitor_memory_threshold': number
  'performance_setting.monitor_disk_threshold': number
  'perf_metrics_setting.enabled': boolean
  'perf_metrics_setting.flush_interval': number
  'perf_metrics_setting.bucket_time': 'hour' | 'minute' | '5min'
  'perf_metrics_setting.retention_days': number
  'perf_metrics_setting.status_window_hours': number
  'perf_metrics_setting.idle_status_gray': boolean
}

export type SecuritySettings = {
  ModelRequestRateLimitEnabled: boolean
  ModelRequestRateLimitCount: number
  ModelRequestRateLimitSuccessCount: number
  ModelRequestRateLimitDurationMinutes: number
  ModelRequestRateLimitGroup: string
  ModelRequestRateLimitModel: string
  'fetch_setting.enable_ssrf_protection': boolean
  'fetch_setting.allow_private_ip': boolean
  'fetch_setting.domain_filter_mode': boolean
  'fetch_setting.ip_filter_mode': boolean
  'fetch_setting.domain_list': string[]
  'fetch_setting.ip_list': string[]
  // Numbers when an older version of the settings page saved them.
  'fetch_setting.allowed_ports': Array<string | number>
  'fetch_setting.apply_ip_filter_for_domain': boolean
  'token_setting.max_user_tokens': number
}

export type UpstreamChannel = {
  id: number
  name: string
  base_url: string
  status: number
  type?: number
}

export type RatioType =
  | 'model_ratio'
  | 'completion_ratio'
  | 'cache_ratio'
  | 'create_cache_ratio'
  | 'image_ratio'
  | 'audio_ratio'
  | 'audio_completion_ratio'
  | 'model_price'
  | 'billing_mode'
  | 'billing_expr'

export type RatioDifference = {
  current: number | string | null
  upstreams: Record<string, number | string | 'same'>
  confidence: Record<string, boolean>
}

export type DifferencesMap = Record<
  string,
  Partial<Record<RatioType, RatioDifference>>
>

export type PricingSyncValues = Partial<Record<RatioType, number | string>>
export type PricingSyncModels = Record<
  string,
  { current: PricingSyncValues; upstreams: Record<string, PricingSyncValues> }
>

export type UpstreamChannelsResponse = {
  success: boolean
  message: string
  data: UpstreamChannel[]
}

export type UpstreamConfig = {
  id: number
  name: string
  base_url: string
  endpoint: string
}

export type FetchUpstreamRatiosRequest = {
  include_unchanged?: boolean
  upstreams: UpstreamConfig[]
  timeout: number
}

export type TestResult = {
  name: string
  status: 'success' | 'error'
  error?: string
}

export type UpstreamRatiosResponse = {
  success: boolean
  message: string
  data: {
    differences: DifferencesMap
    prices: PricingSyncModels
    test_results: TestResult[]
  }
}
