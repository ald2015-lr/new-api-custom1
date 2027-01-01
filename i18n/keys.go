package i18n

// Message keys of i18n/locales/*.yaml, for text the backend translates itself:
// errors returned to AI clients, emails and notifications. Web console messages
// are not listed here; the web console translates them (see common.Message).

// Errors returned to AI clients
const (
	MsgDatabaseError          = "common.database_error"
	MsgAuthUserBanned         = "auth.user_banned"
	MsgTokenGetInfoFailed     = "token.get_info_failed"
	MsgTokenInvalid           = "token.invalid"
	MsgTokenNotProvided       = "token.not_provided"
	MsgTokenStatusUnavailable = "token.status_unavailable"

	MsgAuthClientIPUnresolved     = "auth.client_ip_unresolved"
	MsgAuthTokenIPNotAllowed      = "auth.token_ip_not_allowed"
	MsgAuthTokenGroupForbidden    = "auth.token_group_forbidden"
	MsgAuthTokenGroupDeprecated   = "auth.token_group_deprecated"
	MsgAuthChannelSelectForbidden = "auth.channel_select_forbidden"

	MsgRateLimitReached           = "rate_limit.reached"
	MsgRateLimitTotalReached      = "rate_limit.total_reached"
	MsgTokenRateLimitReached      = "rate_limit.token_reached"
	MsgModelRateLimitReached      = "rate_limit.model_reached"
	MsgModelRateLimitTotalReached = "rate_limit.model_total_reached"
	// Prefix and suffix rules, which name the requested model and the rule's
	// pattern, counting each model on its own or all of them together.
	MsgModelRuleReached            = "rate_limit.model_rule_reached"
	MsgModelRuleTotalReached       = "rate_limit.model_rule_total_reached"
	MsgModelRuleSharedReached      = "rate_limit.model_rule_shared_reached"
	MsgModelRuleSharedTotalReached = "rate_limit.model_rule_shared_total_reached"

	MsgDistributorInvalidRequest               = "distributor.invalid_request"
	MsgDistributorInvalidChannelId             = "distributor.invalid_channel_id"
	MsgDistributorChannelDisabled              = "distributor.channel_disabled"
	MsgDistributorTokenNoModelAccess           = "distributor.token_no_model_access"
	MsgDistributorTokenModelForbidden          = "distributor.token_model_forbidden"
	MsgDistributorModelNameRequired            = "distributor.model_name_required"
	MsgDistributorInvalidPlayground            = "distributor.invalid_playground_request"
	MsgDistributorGroupAccessDenied            = "distributor.group_access_denied"
	MsgDistributorGetChannelFailed             = "distributor.get_channel_failed"
	MsgDistributorModelNotFound                = "distributor.model_not_found"
	MsgDistributorNoAvailableChannel           = "distributor.no_available_channel"
	MsgDistributorNoAvailableChannelTaskPlugin = "distributor.no_available_channel_task_plugin"
	MsgDistributorInvalidParseModel            = "distributor.invalid_request_parse_model"

	MsgQuotaUserInsufficient             = "quota.user_insufficient"
	MsgQuotaPreConsumeInsufficient       = "quota.pre_consume_insufficient"
	MsgQuotaSubscriptionInsufficient     = "quota.subscription_insufficient"
	MsgRelayModelPriceNotConfigured      = "relay.model_price_not_configured"
	MsgRelayModelPriceNotConfiguredAdmin = "relay.model_price_not_configured_admin"
	MsgRelayTaskUsagePriceUnsupported    = "relay.task_usage_price_unsupported"
	MsgRelaySharedTaskPriceNeedsOverride = "relay.shared_task_price_needs_override"
	MsgRelayTaskPriceNotConfigured       = "relay.task_price_not_configured"
	MsgRelayTaskChannelDisabled          = "relay.task_channel_disabled"
	MsgRelayGroupSaturated               = "relay.group_saturated"
	MsgRelayGroupUpstreamSaturated       = "relay.group_upstream_saturated"
	MsgRelayRetryGetChannelFailed        = "relay.retry_get_channel_failed"
	MsgRelayRetryNoAvailableChannel      = "relay.retry_no_available_channel"
	MsgRelayAccessTokenUnsupported       = "relay.access_token_unsupported"
	MsgRelayRequestRejected              = "relay.request_rejected"
	MsgRelayRequestPluginFailed          = "relay.request_plugin_failed"
	MsgRelayResponseRejected             = "relay.response_rejected"
	MsgRelayUpstreamNoOutput             = "relay.upstream_no_output"

	// NovelAI native image routes (/ai/generate-image and /v1/ai/generate-image)
	MsgNovelAIRequestInvalid      = "novelai.request_invalid"
	MsgNovelAIContentTypeInvalid  = "novelai.content_type_invalid"
	MsgEmbeddingChatModel         = "embedding.chat_model"
	MsgNovelAIRequestFieldMissing = "novelai.request_field_missing"
	MsgNovelAIMultipartInvalid    = "novelai.multipart_invalid"
	MsgNovelAIFieldRepeated       = "novelai.field_repeated"
	MsgNovelAIParametersInvalid   = "novelai.parameters_invalid"
	MsgNovelAINSamplesInvalid     = "novelai.n_samples_invalid"
	MsgNovelAIChannelUnsupported  = "novelai.channel_unsupported"
	MsgNovelAIChannelNativeOnly   = "novelai.channel_native_only"

	// NovelAI channels converting OpenAI-format image requests
	MsgNovelAIFieldUnsupported       = "novelai.field_unsupported"
	MsgNovelAIFieldInvalid           = "novelai.field_invalid"
	MsgNovelAIFieldRange             = "novelai.field_range"
	MsgNovelAIFieldValue             = "novelai.field_value"
	MsgNovelAIFieldRelayOwned        = "novelai.field_relay_owned"
	MsgNovelAINSamplesMismatch       = "novelai.n_samples_mismatch"
	MsgNovelAINTooLarge              = "novelai.n_too_large"
	MsgNovelAISizeInvalid            = "novelai.size_invalid"
	MsgNovelAIDimensionsInvalid      = "novelai.dimensions_invalid"
	MsgNovelAIModelUnsupported       = "novelai.model_unsupported"
	MsgNovelAIInpaintingNeedsMask    = "novelai.inpainting_needs_mask"
	MsgNovelAIImageMissing           = "novelai.image_missing"
	MsgNovelAIImageMultiple          = "novelai.image_multiple"
	MsgNovelAIImageInvalid           = "novelai.image_invalid"
	MsgNovelAIImageFetchFailed       = "novelai.image_fetch_failed"
	MsgNovelAIMaskEmpty              = "novelai.mask_empty"
	MsgNovelAITransparentUnsupported = "novelai.transparent_unsupported"
	MsgNovelAICharactersTooMany      = "novelai.characters_too_many"
	MsgNovelAIPassThroughUnsupported = "novelai.pass_through_unsupported"
	MsgNovelAINoImage                = "novelai.no_image"
	MsgNovelAIQueueFull              = "novelai.queue_full"
	MsgNovelAIQueueTimeout           = "novelai.queue_timeout"
	MsgNovelAIQueueStopped           = "novelai.queue_stopped"
	MsgNovelAIStreamFailed           = "novelai.stream_failed"
	MsgNovelAIStreamIncomplete       = "novelai.stream_incomplete"
	MsgNovelAIChatPromptMissing      = "novelai.chat_prompt_missing"
	// A NovelAI account out of Anlas, for a request that cannot be generated
	// without them: a V5 model without its free allowance, and any other.
	MsgNovelAINoAnlasV5 = "novelai.no_anlas_v5"
	MsgNovelAINoAnlas   = "novelai.no_anlas"
	// A request of a token that uses NovelAI's free allowance only that
	// cannot be generated within it: the V5 allowance used up (with about
	// when it is back, Wait being one of the wait keys), the channel's
	// accounts, a channel that is not a NovelAI channel, and a request that
	// needs Anlas (Reason being one of the reason keys) or has no free form.
	MsgNovelAIFreeOnlyV5Wait          = "novelai.free_only_v5_wait"
	MsgNovelAIFreeOnlyV5              = "novelai.free_only_v5"
	MsgNovelAIFreeOnlyAccounts        = "novelai.free_only_accounts"
	MsgNovelAIFreeOnlyChannel         = "novelai.free_only_channel"
	MsgNovelAIFreeOnlyNeedsAnlas      = "novelai.free_only_needs_anlas"
	MsgNovelAIFreeOnlyUnplanned       = "novelai.free_only_unplanned"
	MsgNovelAIFreeOnlyReasonPrecise   = "novelai.free_only_reason_precise"
	MsgNovelAIFreeOnlyReasonVibes     = "novelai.free_only_reason_vibes"
	MsgNovelAIFreeOnlyReasonModel     = "novelai.free_only_reason_model"
	MsgNovelAIFreeOnlyReasonEdit      = "novelai.free_only_reason_edit"
	MsgNovelAIFreeOnlyReasonEditsPaid = "novelai.free_only_reason_edits_paid"
	MsgNovelAIWaitMinutes             = "novelai.wait_minutes"
	MsgNovelAIWaitHours               = "novelai.wait_hours"

	// Root notices of a NovelAI channel's keys (service/novelai_account.go).
	MsgNovelAIV5UsedUpSubject             = "novelai.v5_used_up_subject"
	MsgNovelAIV5UsedUpContent             = "novelai.v5_used_up_content"
	MsgNovelAIV5UsedUpRefill              = "novelai.v5_used_up_refill"
	MsgNovelAISubscriptionInactiveSubject = "novelai.subscription_inactive_subject"
	MsgNovelAISubscriptionInactiveContent = "novelai.subscription_inactive_content"

	// Gemini channels in free key mode. Users never see these: a channel in
	// that mode answers them as Google's plain rate limit and keeps them for
	// administrators.
	MsgGeminiFreeKeyNotFree    = "gemini_free_key.not_free"
	MsgGeminiFreeKeyNoKey      = "gemini_free_key.no_key"
	MsgGeminiFreeKeyTooLarge   = "gemini_free_key.too_large"
	MsgGeminiFreeKeyNoCapacity = "gemini_free_key.no_capacity"
	MsgGeminiFreeKeyTierError  = "gemini_free_key.tier_error"
	// The parts of the key summary in those messages.
	MsgGeminiFreeKeyKeys              = "gemini_free_key.keys"
	MsgGeminiFreeKeyKeysTried         = "gemini_free_key.keys_tried"
	MsgGeminiFreeKeyKeysRejected      = "gemini_free_key.keys_rejected"
	MsgGeminiFreeKeyKeysNotFree       = "gemini_free_key.keys_not_free"
	MsgGeminiFreeKeyKeysPausedDay     = "gemini_free_key.keys_paused_day"
	MsgGeminiFreeKeyKeysDayFull       = "gemini_free_key.keys_day_full"
	MsgGeminiFreeKeyKeysPausedMinute  = "gemini_free_key.keys_paused_minute"
	MsgGeminiFreeKeyKeysPausedUnknown = "gemini_free_key.keys_paused_unknown"
	MsgGeminiFreeKeyKeysRPMFull       = "gemini_free_key.keys_rpm_full"
	MsgGeminiFreeKeyKeysTPMFull       = "gemini_free_key.keys_tpm_full"
	MsgGeminiFreeKeyKeysReady         = "gemini_free_key.keys_ready"
	MsgGeminiFreeKeyKeysSeparator     = "gemini_free_key.keys_separator"

	// Content moderation of an OpenAI channel rejected the request. The same
	// flagged text answers an OpenAI flag and a rule hit, so users cannot tell
	// which layer fired.
	MsgModerationFlagged          = "moderation.flagged"
	MsgModerationUnavailable      = "moderation.unavailable"
	MsgModerationUnsupported      = "moderation.unsupported"
	MsgModerationUnsupportedInput = "moderation.unsupported_input"
)

// Emails and the name of the token created at registration, in the
// recipient's language
const (
	MsgUserDefaultTokenName = "user.default_token_name"

	MsgEmailVerificationSubject  = "email.verification.subject"
	MsgEmailVerificationGreeting = "email.verification.greeting"
	MsgEmailVerificationCode     = "email.verification.code"
	MsgEmailVerificationValidity = "email.verification.validity"

	MsgEmailPasswordResetSubject      = "email.password_reset.subject"
	MsgEmailPasswordResetGreeting     = "email.password_reset.greeting"
	MsgEmailPasswordResetLink         = "email.password_reset.link"
	MsgEmailPasswordResetLinkFallback = "email.password_reset.link_fallback"
	MsgEmailPasswordResetValidity     = "email.password_reset.validity"
	MsgEmailPasswordResetSingleUse    = "email.password_reset.single_use"
	MsgEmailPasswordResetNextStep     = "email.password_reset.next_step"

	MsgEmailBindingSubject     = "email.binding.subject"
	MsgEmailBindingNewIntro    = "email.binding.new_intro"
	MsgEmailBindingOldIntro    = "email.binding.old_intro"
	MsgEmailBindingCode        = "email.binding.code"
	MsgEmailBindingNewValidity = "email.binding.new_validity"
	MsgEmailBindingOldValidity = "email.binding.old_validity"

	MsgEmailLoginCodeSubject      = "email.login_code.subject"
	MsgEmailLoginCodeIntro        = "email.login_code.intro"
	MsgEmailLoginCodeIntroLinked  = "email.login_code.intro_linked"
	MsgEmailLoginCodeIntroAdd     = "email.login_code.intro_add"
	MsgEmailLoginCodeIntroReplace = "email.login_code.intro_replace"
	MsgEmailLoginCodeValidity     = "email.login_code.validity"
	MsgEmailLoginCodeAdvice       = "email.login_code.advice"
	MsgEmailLoginCodeAdviceLinked = "email.login_code.advice_linked"
	MsgEmailLoginCodeAdviceAdd    = "email.login_code.advice_add"
	MsgEmailLoginCodeTestSubject  = "email.login_code.test_subject"
	MsgEmailLoginCodeTest         = "email.login_code.test"
	MsgEmailLoginCodeTestValidity = "email.login_code.test_validity"

	MsgEmailSecurityNoticeSubject = "email.security_notice.subject"
	MsgEmailSecurityNoticeChanged = "email.security_notice.changed"
	MsgEmailSecurityNoticeAdvice  = "email.security_notice.advice"
	// For a change the reader cannot have made: an administrator did.
	MsgEmailSecurityNoticeAdviceAdmin = "email.security_notice.advice_admin"

	MsgSecurityEventPasswordUpdated      = "email.security_event.password_updated"
	MsgSecurityEventEmailChangeRequested = "email.security_event.email_change_requested"
	MsgSecurityEventEmailChanged         = "email.security_event.email_changed"
	MsgSecurityEventEmailConfirmed       = "email.security_event.email_confirmed"
	MsgSecurityEventEmailChangedByAdmin  = "email.security_event.email_changed_by_admin"
	MsgSecurityEventEmailRemovedByAdmin  = "email.security_event.email_removed_by_admin"
	MsgSecurityEventLoginLinked          = "email.security_event.login_linked"
	MsgSecurityEventLoginUnlinked        = "email.security_event.login_unlinked"
	MsgSecurityEventWeChatLinked         = "email.security_event.wechat_linked"
)

// Low-quota notices, in the recipient's saved language
const (
	MsgNotifyQuotaLowTitle             = "notify.quota_low_title"
	MsgNotifySubscriptionQuotaLowTitle = "notify.subscription_quota_low_title"
	MsgNotifyQuotaLowBark              = "notify.quota_low_bark"
	MsgNotifyQuotaLowGotify            = "notify.quota_low_gotify"
	MsgNotifyQuotaLowEmail             = "notify.quota_low_email"
)

// Channel notices sent to administrators who receive them and to model update
// watchers
const (
	MsgChannelNotifyDisabledSubject  = "channel.notify_disabled_subject"
	MsgChannelNotifyDisabledContent  = "channel.notify_disabled_content"
	MsgChannelNotifyEnabledSubject   = "channel.notify_enabled_subject"
	MsgChannelNotifyEnabledContent   = "channel.notify_enabled_content"
	MsgChannelNotifyScheduledSubject = "channel.notify_scheduled_subject"
	MsgChannelTestCompletedSubject   = "channel.test_completed_subject"
	MsgChannelTestCompletedContent   = "channel.test_completed_content"
	MsgChannelResponseTimeExceeded   = "channel.response_time_exceeded"

	MsgChannelUpstreamUpdateNotifySubject   = "channel.upstream_update_notify_subject"
	MsgChannelUpstreamUpdateSummary         = "channel.upstream_update_summary"
	MsgChannelUpstreamUpdateChangedChannels = "channel.upstream_update_changed_channels"
	MsgChannelUpstreamUpdateMoreChannels    = "channel.upstream_update_more_channels"
	MsgChannelUpstreamUpdateAddedModels     = "channel.upstream_update_added_models"
	MsgChannelUpstreamUpdateRemovedModels   = "channel.upstream_update_removed_models"
	MsgChannelUpstreamUpdateFailedChannels  = "channel.upstream_update_failed_channels"
	MsgChannelUpstreamUpdateMoreOmitted     = "channel.upstream_update_more_omitted"
)

// Recharge-gated group messages
const (
	MsgGroupAccessTopupRequired = "group_access.topup_required"
	MsgGroupAccessTopupEnded    = "group_access.topup_ended"
	MsgGroupAccessWhitelistOnly = "group_access.whitelist_only"

	// Channel quota limit
	MsgChannelQuotaExhausted = "channel_quota.exhausted"
)

// Per-user usage restrictions
const (
	MsgUserModelDenied = "user_access.model_denied"
	MsgUserGroupDenied = "user_access.group_denied"
)

// Model fingerprint audit notices (root only). Each pair belongs to the
// notice kind of the same name that service/fingerprint's NotifyRoot sends;
// the params of each kind are listed in its notice table.
const (
	MsgFingerprintLogSelfCheckFailedSubject        = "fingerprint.log_self_check_failed_subject"
	MsgFingerprintLogSelfCheckFailedContent        = "fingerprint.log_self_check_failed_content"
	MsgFingerprintLogKeyProblemSubject             = "fingerprint.log_key_problem_subject"
	MsgFingerprintLogKeyProblemContent             = "fingerprint.log_key_problem_content"
	MsgFingerprintAnchorOverdueSubject             = "fingerprint.anchor_overdue_subject"
	MsgFingerprintAnchorOverdueContent             = "fingerprint.anchor_overdue_content"
	MsgFingerprintOTSCalendarsShortSubject         = "fingerprint.ots_calendars_short_subject"
	MsgFingerprintOTSCalendarsShortContent         = "fingerprint.ots_calendars_short_content"
	MsgFingerprintOTSUnconfirmedSubject            = "fingerprint.ots_unconfirmed_subject"
	MsgFingerprintOTSUnconfirmedContent            = "fingerprint.ots_unconfirmed_content"
	MsgFingerprintRekorFailedSubject               = "fingerprint.rekor_failed_subject"
	MsgFingerprintRekorFailedContent               = "fingerprint.rekor_failed_content"
	MsgFingerprintAnchorKeyMissingSubject          = "fingerprint.anchor_key_missing_subject"
	MsgFingerprintAnchorKeyMissingContent          = "fingerprint.anchor_key_missing_content"
	MsgFingerprintAuditAccountUnfundedSubject      = "fingerprint.audit_account_unfunded_subject"
	MsgFingerprintAuditAccountUnfundedContent      = "fingerprint.audit_account_unfunded_content"
	MsgFingerprintAuditAccountLowBalanceSubject    = "fingerprint.audit_account_low_balance_subject"
	MsgFingerprintAuditAccountLowBalanceContent    = "fingerprint.audit_account_low_balance_content"
	MsgFingerprintAuditAccountUnauthorizedSubject  = "fingerprint.audit_account_unauthorized_subject"
	MsgFingerprintAuditAccountUnauthorizedContent  = "fingerprint.audit_account_unauthorized_content"
	MsgFingerprintAuditAccountTamperedSubject      = "fingerprint.audit_account_tampered_subject"
	MsgFingerprintAuditAccountTamperedContent      = "fingerprint.audit_account_tampered_content"
	MsgFingerprintE2ENetworkRefusedSubject         = "fingerprint.e2e_network_refused_subject"
	MsgFingerprintE2ENetworkRefusedContent         = "fingerprint.e2e_network_refused_content"
	MsgFingerprintE2EOriginRedirectSubject         = "fingerprint.e2e_origin_redirect_subject"
	MsgFingerprintE2EOriginRedirectContent         = "fingerprint.e2e_origin_redirect_content"
	MsgFingerprintAuditAccountKeyUnreadableSubject = "fingerprint.audit_account_key_unreadable_subject"
	MsgFingerprintAuditAccountKeyUnreadableContent = "fingerprint.audit_account_key_unreadable_content"
	MsgFingerprintModelUnavailableSubject          = "fingerprint.model_unavailable_subject"
	MsgFingerprintModelUnavailableContent          = "fingerprint.model_unavailable_content"
	MsgFingerprintPassiveAlarmSubject              = "fingerprint.passive_alarm_subject"
	MsgFingerprintPassiveAlarmContent              = "fingerprint.passive_alarm_content"
	MsgFingerprintBaselineStaleSubject             = "fingerprint.baseline_stale_subject"
	MsgFingerprintBaselineStaleContent             = "fingerprint.baseline_stale_content"
	MsgFingerprintBaselineAgingSubject             = "fingerprint.baseline_aging_subject"
	MsgFingerprintBaselineAgingContent             = "fingerprint.baseline_aging_content"
	MsgFingerprintBaselineNotAcceptedSubject       = "fingerprint.baseline_not_accepted_subject"
	MsgFingerprintBaselineNotAcceptedContent       = "fingerprint.baseline_not_accepted_content"
	MsgFingerprintDriftFailedSubject               = "fingerprint.drift_failed_subject"
	MsgFingerprintDriftFailedContent               = "fingerprint.drift_failed_content"
	MsgFingerprintBankLowSubject                   = "fingerprint.bank_low_subject"
	MsgFingerprintBankLowContent                   = "fingerprint.bank_low_content"
	MsgFingerprintConfirmUnresolvedSubject         = "fingerprint.confirm_unresolved_subject"
	MsgFingerprintConfirmUnresolvedContent         = "fingerprint.confirm_unresolved_content"
	MsgFingerprintIncidentOpenedSubject            = "fingerprint.incident_opened_subject"
	MsgFingerprintIncidentOpenedContent            = "fingerprint.incident_opened_content"
	MsgFingerprintL1FlagSubject                    = "fingerprint.l1_flag_subject"
	MsgFingerprintL1FlagContent                    = "fingerprint.l1_flag_content"
	MsgFingerprintL0FlagSubject                    = "fingerprint.l0_flag_subject"
	MsgFingerprintL0FlagContent                    = "fingerprint.l0_flag_content"
	MsgFingerprintChannelRejectSubject             = "fingerprint.channel_reject_subject"
	MsgFingerprintChannelRejectContent             = "fingerprint.channel_reject_content"
	MsgFingerprintBudgetFrequencyLoweredSubject    = "fingerprint.budget_frequency_lowered_subject"
	MsgFingerprintBudgetFrequencyLoweredContent    = "fingerprint.budget_frequency_lowered_content"
	MsgFingerprintBudgetConfirmOverdraftSubject    = "fingerprint.budget_confirm_overdraft_subject"
	MsgFingerprintBudgetConfirmOverdraftContent    = "fingerprint.budget_confirm_overdraft_content"
	MsgFingerprintReferenceUnpricedSubject         = "fingerprint.reference_unpriced_subject"
	MsgFingerprintReferenceUnpricedContent         = "fingerprint.reference_unpriced_content"
	MsgFingerprintAuditWindowMissedSubject         = "fingerprint.audit_window_missed_subject"
	MsgFingerprintAuditWindowMissedContent         = "fingerprint.audit_window_missed_content"
	MsgFingerprintMethodIncompatibleSubject        = "fingerprint.method_incompatible_subject"
	MsgFingerprintMethodIncompatibleContent        = "fingerprint.method_incompatible_content"
	MsgFingerprintLineupReviewPendingSubject       = "fingerprint.lineup_review_pending_subject"
	MsgFingerprintLineupReviewPendingContent       = "fingerprint.lineup_review_pending_content"
	MsgFingerprintFillersUnavailableSubject        = "fingerprint.fillers_unavailable_subject"
	MsgFingerprintFillersUnavailableContent        = "fingerprint.fillers_unavailable_content"
	MsgFingerprintFillerCorpusLowSubject           = "fingerprint.filler_corpus_low_subject"
	MsgFingerprintFillerCorpusLowContent           = "fingerprint.filler_corpus_low_content"
	MsgFingerprintFillerReviewPendingSubject       = "fingerprint.filler_review_pending_subject"
	MsgFingerprintFillerReviewPendingContent       = "fingerprint.filler_review_pending_content"
	MsgFingerprintAuditStoppedSubject              = "fingerprint.audit_stopped_subject"
	MsgFingerprintAuditStoppedContent              = "fingerprint.audit_stopped_content"
	MsgFingerprintAccountMissingSubject            = "fingerprint.account_missing_subject"
	MsgFingerprintAccountMissingContent            = "fingerprint.account_missing_content"
	MsgFingerprintReferenceGroupLeakSubject        = "fingerprint.reference_group_leak_subject"
	MsgFingerprintReferenceGroupLeakContent        = "fingerprint.reference_group_leak_content"
	MsgFingerprintQuickFindingSubject              = "fingerprint.quick_finding_subject"
	MsgFingerprintQuickFindingContent              = "fingerprint.quick_finding_content"
	MsgFingerprintQuickConfirmedSubject            = "fingerprint.quick_confirmed_subject"
	MsgFingerprintQuickConfirmedContent            = "fingerprint.quick_confirmed_content"
	MsgFingerprintQuickDailyStartedSubject         = "fingerprint.quick_daily_started_subject"
	MsgFingerprintQuickDailyStartedContent         = "fingerprint.quick_daily_started_content"
)
