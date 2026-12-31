package model

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

const (
	logOtherAdminInfoKey    = "admin_info"
	logOtherRootInfoKey     = "root_info"
	logOtherAuditInfoKey    = "audit_info"
	logOtherContentPartsKey = "content_parts"

	logOtherResponseModelKey = "response_model"

	logOtherRejectReasonKey = "reject_reason"
	logOtherRejectCodeKey   = "reject_code"

	// logOtherSiteIpKey in root_info marks a log whose address was recorded for
	// root (common.UserIpRecordEnabled) and not because its user wanted that.
	logOtherSiteIpKey = "site_ip"
	// logOtherRequestDetailKey in root_info marks a log whose request has a
	// RequestDetail, for root and the administrators who may read those.
	logOtherRequestDetailKey = "request_detail"
)

// legacySensitiveLogOtherKeys are historical top-level fields that must never
// be written via SetPublic and must be stripped from user-visible projections.
var legacySensitiveLogOtherKeys = []string{
	"channel_id",
	"channel_name",
	"channel_type",
	logOtherRejectReasonKey,
}

// What an export without costs and tokens keeps of a log's other: most of the
// public keys are about the price, so only these stay, and all of admin_info but
// the keys below.
var (
	logOtherKeysWithoutUsage = []string{
		logOtherAdminInfoKey, logOtherRootInfoKey, logOtherAuditInfoKey, logOtherContentPartsKey, logOtherResponseModelKey, logOtherRejectCodeKey,
		"client_task", "empty_failure", "error_code", "error_type", "fingerprint_probe", "frt", "is_model_mapped", "is_system_prompt_overwritten", "is_task",
		"po", "reasoning_effort", "request_conversion", "request_path", "request_plugins", "result_discarded", "status_code", "stream_status", "task_id", "task_sync",
		"tool_use", "upstream_model_name",
	}
	logAdminInfoUsageKeys = []string{"gemini_free_key", "provider_bill", "quota_saturation", "settlement_failure"}
)

type logOtherVisibility int

const (
	logOtherVisibilityUser logOtherVisibility = iota
	logOtherVisibilityAdmin
	// An administrator with ops:read also sees root_info, but not what is for
	// root alone: the addresses that the site records.
	logOtherVisibilityOps
	logOtherVisibilityRoot
)

// LogOther separates usage-log metadata by the audience allowed to see it.
// Its maps stay private so callers cannot accidentally place privileged fields
// in the user-visible top level.
type LogOther struct {
	public    map[string]any
	adminInfo map[string]any
	rootInfo  map[string]any
	auditInfo map[string]any
}

func NewLogOther() *LogOther {
	return &LogOther{}
}

func isReservedLogOtherKey(key string) bool {
	switch key {
	case logOtherAdminInfoKey, logOtherRootInfoKey, logOtherAuditInfoKey, logOtherRejectCodeKey:
		return true
	default:
		return slices.Contains(legacySensitiveLogOtherKeys, key)
	}
}

// SetPublic records metadata that log owners may receive from self/token log APIs.
// It rejects role-scoped and legacy-sensitive keys so new writers cannot recreate
// the historical channel/reject-reason leak, and reject_code, which only the
// read-time projection sets.
func (o *LogOther) SetPublic(key string, value any) bool {
	if o == nil || key == "" || isReservedLogOtherKey(key) {
		return false
	}
	if o.public == nil {
		o.public = make(map[string]any)
	}
	o.public[key] = value
	return true
}

func (o *LogOther) MergePublic(values map[string]any) {
	for key, value := range values {
		o.SetPublic(key, value)
	}
}

// setContent stores structured content under content_parts, which the web
// console renders in the viewer's language, and returns the English text kept
// in the content column for exports and API callers.
func (o *LogOther) setContent(parts []*common.Message) string {
	if len(parts) == 0 {
		return ""
	}
	o.SetPublic(logOtherContentPartsKey, parts)
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		texts = append(texts, part.Error())
	}
	return strings.Join(texts, ", ")
}

func (o *LogOther) SetAdmin(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.adminInfo == nil {
		o.adminInfo = make(map[string]any)
	}
	o.adminInfo[key] = value
	return true
}

func (o *LogOther) MergeAdmin(values map[string]any) {
	for key, value := range values {
		o.SetAdmin(key, value)
	}
}

func (o *LogOther) SetRoot(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.rootInfo == nil {
		o.rootInfo = make(map[string]any)
	}
	o.rootInfo[key] = value
	return true
}

func (o *LogOther) MergeRoot(values map[string]any) {
	for key, value := range values {
		o.SetRoot(key, value)
	}
}

func (o *LogOther) SetAudit(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.auditInfo == nil {
		o.auditInfo = make(map[string]any)
	}
	o.auditInfo[key] = value
	return true
}

func (o *LogOther) MergeAudit(values map[string]any) {
	for key, value := range values {
		o.SetAudit(key, value)
	}
}

func copyLogOtherMap(values map[string]any) map[string]any {
	if len(values) == 0 {
		return nil
	}
	copyValues := make(map[string]any, len(values))
	maps.Copy(copyValues, values)
	return copyValues
}

func (o *LogOther) toMap() map[string]any {
	result := make(map[string]any)
	if o == nil {
		return result
	}

	maps.Copy(result, o.public)
	if adminInfo := copyLogOtherMap(o.adminInfo); len(adminInfo) > 0 {
		result[logOtherAdminInfoKey] = adminInfo
	}
	if auditInfo := copyLogOtherMap(o.auditInfo); len(auditInfo) > 0 {
		result[logOtherAuditInfoKey] = auditInfo
	}
	if rootInfo := copyLogOtherMap(o.rootInfo); len(rootInfo) > 0 {
		result[logOtherRootInfoKey] = rootInfo
	}
	return result
}

func (o *LogOther) jsonString() string {
	if o == nil {
		return ""
	}
	data, err := common.Marshal(o.toMap())
	if err != nil {
		common.SysError(common.LogText("failed to marshal log other: %s", err.Error()))
		return ""
	}
	return string(data)
}

// JSONString returns the complete stored representation, including all
// privileged scopes. API projections must use the role-specific formatter.
func (o *LogOther) JSONString() string {
	return o.jsonString()
}

// Snapshot returns a detached top-level view for tests and read-only
// inspection. Mutating it cannot add or replace fields in LogOther.
func (o *LogOther) Snapshot() map[string]any {
	if o == nil {
		return nil
	}
	return o.toMap()
}

func (o *LogOther) MarshalJSON() ([]byte, error) {
	return common.Marshal(o.toMap())
}

func normalizeLegacyRejectReason(values map[string]json.RawMessage) bool {
	rejectReason, ok := values[logOtherRejectReasonKey]
	if !ok {
		return false
	}

	adminInfo := make(map[string]json.RawMessage)
	if rawAdminInfo, exists := values[logOtherAdminInfoKey]; exists {
		_ = common.Unmarshal(rawAdminInfo, &adminInfo)
	}
	if adminInfo == nil {
		adminInfo = make(map[string]json.RawMessage)
	}
	if _, exists := adminInfo[logOtherRejectReasonKey]; !exists {
		adminInfo[logOtherRejectReasonKey] = rejectReason
	}
	encodedAdminInfo, err := common.Marshal(adminInfo)
	if err != nil {
		return false
	}
	values[logOtherAdminInfoKey] = encodedAdminInfo
	delete(values, logOtherRejectReasonKey)
	return true
}

// publicRejectCode returns the reason code every reader of a stored log row
// may see: why its answer has no output or stopped early. It is derived from
// the raw reject reason, which stays admin-only: rows may hold any text there,
// so a reason other than the ones the relay writes has no code.
func publicRejectCode(values map[string]json.RawMessage) string {
	var adminInfo map[string]json.RawMessage
	_ = common.Unmarshal(values[logOtherAdminInfoKey], &adminInfo)
	rawReason, scoped := adminInfo[logOtherRejectReasonKey]
	if !scoped {
		rawReason = values[logOtherRejectReasonKey]
	}
	var reason string
	if err := common.Unmarshal(rawReason, &reason); err != nil {
		return ""
	}
	switch {
	case reason == "claude_stop_reason=refusal", reason == "openai_finish_reason=refusal":
		return "refusal"
	case reason == "openai_finish_reason=content_filter", reason == "openai_finish_reason=sensitive",
		strings.HasPrefix(reason, "gemini_finish_reason="):
		return "content_filter"
	case strings.HasPrefix(reason, "gemini_block_reason="):
		return "prompt_blocked"
	case reason == "gemini_empty_candidates":
		return "empty_answer"
	default:
		return ""
	}
}

// format shapes the log for a reader. Every list, search and export of logs goes
// through it. The address stays only for root when the site recorded it, and when
// other cannot tell whether it did. requestDetails is whether an administrator may
// read the detailed logs of requests. Nobody gets the network details of a failure.
func (log *Log) format(visibility logOtherVisibility, requestDetails bool) {
	if log.Type == LogTypeError || log.Type == LogTypeRefund {
		log.Content = common.PublicErrorText(log.Content)
	}
	var siteIp bool
	log.Other, siteIp = formatLogOtherJSON(log.Other, visibility, requestDetails)
	log.Other = common.PublicErrorFieldsJSON(log.Other)
	if siteIp && visibility != logOtherVisibilityRoot {
		log.Ip = ""
	}
}

// projectRootInfo leaves in root_info what a reader other than root may see: all
// but the marks with ops:read, else nothing. The mark of a detailed log stays for
// an administrator who may read those, with ops:read or without. siteIp reports
// that the mark of an address that the site recorded was there or may have been.
func projectRootInfo(values map[string]json.RawMessage, visibility logOtherVisibility, requestDetails bool) (siteIp bool, changed bool) {
	raw, exists := values[logOtherRootInfoKey]
	if !exists {
		return false, false
	}
	var rootInfo map[string]json.RawMessage
	if err := common.Unmarshal(raw, &rootInfo); err != nil {
		delete(values, logOtherRootInfoKey)
		return true, true
	}
	_, siteIp = rootInfo[logOtherSiteIpKey]
	detail, recorded := rootInfo[logOtherRequestDetailKey]
	showDetail := recorded && requestDetails && visibility != logOtherVisibilityUser
	if visibility == logOtherVisibilityOps && !siteIp && recorded == showDetail {
		return false, false
	}
	if visibility == logOtherVisibilityOps {
		delete(rootInfo, logOtherSiteIpKey)
		delete(rootInfo, logOtherRequestDetailKey)
	} else {
		rootInfo = map[string]json.RawMessage{}
	}
	if showDetail {
		rootInfo[logOtherRequestDetailKey] = detail
	}
	rest, err := common.Marshal(rootInfo)
	if err != nil || len(rootInfo) == 0 {
		delete(values, logOtherRootInfoKey)
	} else {
		values[logOtherRootInfoKey] = rest
	}
	return siteIp, true
}

// formatLogOtherJSON applies the role projection while keeping untouched JSON
// values as RawMessage. This preserves integers larger than JavaScript's safe
// range instead of round-tripping them through float64. siteIp reports for
// everybody but root that the address of the log is for root only.
func formatLogOtherJSON(value string, visibility logOtherVisibility, requestDetails bool) (formatted string, siteIp bool) {
	if value == "" {
		return "", false
	}

	var values map[string]json.RawMessage
	if err := common.UnmarshalJsonStr(value, &values); err != nil {
		if visibility == logOtherVisibilityRoot {
			return value, true
		}
		return "{}", true
	}

	rejectCode := publicRejectCode(values)
	changed := false
	if visibility != logOtherVisibilityRoot {
		siteIp, changed = projectRootInfo(values, visibility, requestDetails)
	}
	if visibility == logOtherVisibilityUser {
		for _, key := range []string{logOtherAdminInfoKey, logOtherAuditInfoKey} {
			if _, exists := values[key]; exists {
				delete(values, key)
				changed = true
			}
		}
		for _, key := range legacySensitiveLogOtherKeys {
			if _, exists := values[key]; exists {
				delete(values, key)
				changed = true
			}
		}
	} else {
		changed = normalizeLegacyRejectReason(values) || changed
	}
	if !common.LogResponseModelEnabled {
		if _, exists := values[logOtherResponseModelKey]; exists {
			delete(values, logOtherResponseModelKey)
			changed = true
		}
	}

	// Only the derived code counts, never one the row stores.
	if _, exists := values[logOtherRejectCodeKey]; exists {
		delete(values, logOtherRejectCodeKey)
		changed = true
	}
	if rejectCode != "" {
		values[logOtherRejectCodeKey] = json.RawMessage(`"` + rejectCode + `"`)
		changed = true
	}

	if !changed {
		return value, siteIp
	}
	encoded, err := common.Marshal(values)
	if err != nil {
		if visibility == logOtherVisibilityRoot {
			return value, siteIp
		}
		return "{}", siteIp
	}
	return string(encoded), siteIp
}

// LogWithoutUsage is a formatted log without what its request cost and the tokens
// it used, for an export that must not add up to the totals of the site.
type LogWithoutUsage struct {
	*Log
	Quota            *int `json:"quota,omitempty"`
	PromptTokens     *int `json:"prompt_tokens,omitempty"`
	CompletionTokens *int `json:"completion_tokens,omitempty"`
}

// WithoutUsage takes the cost and the tokens out of a log, also out of its text:
// of what a charge or a refund says, only the parts without a value stay.
func (log *Log) WithoutUsage() LogWithoutUsage {
	stripped := *log
	charged := log.Type == LogTypeConsume || log.Type == LogTypeRefund
	if charged {
		stripped.Content = ""
	}
	stripped.Other = ""
	var values map[string]json.RawMessage
	if err := common.UnmarshalJsonStr(log.Other, &values); err != nil || values == nil {
		return LogWithoutUsage{Log: &stripped}
	}
	maps.DeleteFunc(values, func(key string, _ json.RawMessage) bool { return !slices.Contains(logOtherKeysWithoutUsage, key) })
	var adminInfo map[string]json.RawMessage
	if err := common.Unmarshal(values[logOtherAdminInfoKey], &adminInfo); err == nil && adminInfo != nil {
		maps.DeleteFunc(adminInfo, func(key string, _ json.RawMessage) bool { return slices.Contains(logAdminInfoUsageKeys, key) })
		values[logOtherAdminInfoKey], _ = common.Marshal(adminInfo)
	}
	if charged {
		var parts []*common.Message
		_ = common.Unmarshal(values[logOtherContentPartsKey], &parts)
		parts = slices.DeleteFunc(parts, func(part *common.Message) bool { return part == nil || len(part.Params) > 0 })
		delete(values, logOtherContentPartsKey)
		if len(parts) > 0 {
			texts := make([]string, 0, len(parts))
			for _, part := range parts {
				texts = append(texts, part.Error())
			}
			stripped.Content = strings.Join(texts, ", ")
			values[logOtherContentPartsKey], _ = common.Marshal(parts)
		}
	}
	if other, err := common.Marshal(values); err == nil {
		stripped.Other = string(other)
	}
	return LogWithoutUsage{Log: &stripped}
}
