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
package fingerprint

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"gorm.io/gorm"
)

// The first-time setup (GET /setup): what each step needs and which comes
// next. The data key and the log key files are read from this node's
// environment and disk, so the answer names the node; with several app
// nodes every one needs the same FINGERPRINT_DATA_KEY and key files.

// Setup steps: the quick track (quick checks, the default audit) in the
// order data_key, e2e_base_url, audit_account, fund_account, enable,
// quick_daily; the deep track (deep comparison, optional) in the order
// vendor_keys, method, log_keys, log_init. "" when a track is done.
const (
	SetupStepDataKey      = "data_key"
	SetupStepE2EBaseURL   = "e2e_base_url"
	SetupStepAuditAccount = "audit_account"
	SetupStepFundAccount  = "fund_account"
	SetupStepEnable       = "enable"
	SetupStepQuickDaily   = "quick_daily"
	SetupStepVendorKeys   = "vendor_keys"
	SetupStepMethod       = "method"
	SetupStepLogKeys      = "log_keys"
	SetupStepLogInit      = "log_init"
)

// registrationQueueDroppedDays is how long a dropped registration is shown.
const registrationQueueDroppedDays = 7

// SetupStatus is the first-time setup view.
type SetupStatus struct {
	Node         string            `json:"node"`
	DataKey      SetupDataKey      `json:"data_key"`
	LogKeys      SetupLogKeys      `json:"log_keys"`
	E2E          SetupE2E          `json:"e2e"`
	Budgets      SetupBudgets      `json:"budgets"`
	AuditAccount SetupAuditAccount `json:"audit_account"`
	VendorKeys   map[string]bool   `json:"vendor_keys"`
	// HaveSource: a vendor key or any reference exists, a source baselines
	// can be registered from (the vendor_keys step is done).
	HaveSource        bool        `json:"have_source"`
	Method            SetupMethod `json:"method"`
	Log               SetupLog    `json:"log"`
	NoticesReachable  bool        `json:"notices_reachable"`
	Enabled           bool        `json:"enabled"`
	QuickCheckEnabled bool        `json:"quick_check_enabled"`
	QuickReady        bool        `json:"quick_ready"`
	AuditReady        bool        `json:"audit_ready"`
	// QuickDailyReady: scheduled quick checks run (the master switch and
	// quick_check_enabled); DeepNeeded: some name has deep comparison on or
	// waiting for its baseline; DeepNextStep: the first undone deep step.
	// NextStep is the first undone quick step, then, while DeepNeeded, the
	// first undone deep step.
	QuickDailyReady bool   `json:"quick_daily_ready"`
	DeepNeeded      bool   `json:"deep_needed"`
	DeepNextStep    string `json:"deep_next_step"`
	NextStep        string `json:"next_step"`
}

// SetupDataKey is this node's data key: whether it is usable, where it comes
// from (env, crypto_secret or ""), why not, and whether it opens the stored
// vendor keys and the default group's audit token (false is the usual sign
// of another data key on this node).
type SetupDataKey struct {
	OK                 bool            `json:"ok"`
	Source             string          `json:"source"`
	Error              *common.Message `json:"error"`
	VendorKeysReadable bool            `json:"vendor_keys_readable"`
}

// SetupLogKeys is this node's log signing and anchor key files.
type SetupLogKeys struct {
	SignerOK bool                       `json:"signer_ok"`
	AnchorOK bool                       `json:"anchor_ok"`
	Origin   string                     `json:"origin"`
	Errors   map[string]*common.Message `json:"errors"`
}

// SetupE2E is the site address of end-to-end audits and site-path quick
// checks; Suggested is the site address setting when it is an https
// origin.
type SetupE2E struct {
	BaseURL     string `json:"base_url"`
	Valid       bool   `json:"valid"`
	Policy      string `json:"policy"`
	LabOverride bool   `json:"lab_override"`
	Suggested   string `json:"suggested"`
}

// SetupBudgets are the daily caps and the registration cap.
type SetupBudgets struct {
	Unit               string  `json:"unit"`
	E2EUSD             float64 `json:"e2e_usd"`
	ReferenceUSD       float64 `json:"reference_usd"`
	QuickUSD           float64 `json:"quick_usd"`
	RegistrationMaxUSD float64 `json:"registration_max_usd"`
}

// SetupAuditAccount is the active audit account of the default group.
type SetupAuditAccount struct {
	Group           string `json:"group"`
	Exists          bool   `json:"exists"`
	Id              int64  `json:"id"`
	UserId          int    `json:"user_id"`
	Username        string `json:"username"`
	Quota           int    `json:"quota"`
	LowBalanceQuota int    `json:"low_balance_quota"`
	LastCheckStatus string `json:"last_check_status"`
}

// SetupMethod is the active method version; Baselines counts the active
// and stale baselines a new version could make incompatible.
type SetupMethod struct {
	ActiveVersion   string `json:"active_version"`
	HasAuditSuite   bool   `json:"has_audit_suite"`
	SettingsChanged bool   `json:"settings_changed"`
	Baselines       int64  `json:"baselines"`
}

// SetupLog is the transparency log.
type SetupLog struct {
	Initialized bool  `json:"initialized"`
	TreeSize    int64 `json:"tree_size"`
}

// setupSummary is what the overview shows of the setup.
type setupSummary struct {
	NextStep        string
	DeepNextStep    string
	QuickReady      bool
	AuditReady      bool
	QuickDailyReady bool
	DeepNeeded      bool
}

// setupFacts are the facts the setup steps are judged on.
type setupFacts struct {
	dataKeyOK, e2eReady, account, funded, haveSource bool
	methodReady, logKeysOK, logInitialized, enabled  bool
	quickDaily, deepNeeded                           bool
}

// summarizeSetup is the readiness of quick checks and of full audits, and
// the first step not done of each track: the quick track (data key, site
// address, audit account, its funds, the master switch, scheduled quick
// checks) and the deep track (a vendor key or reference, the method, the
// log key files, the log itself: InitLog needs audits on, which the quick
// track turns on first). The next step is the quick track's, then the deep
// track's only while deep comparison is needed.
func summarizeSetup(f setupFacts) setupSummary {
	summary := setupSummary{DeepNeeded: f.deepNeeded}
	summary.QuickReady = f.dataKeyOK && f.e2eReady && f.account && f.funded
	summary.AuditReady = summary.QuickReady && f.haveSource && f.methodReady && f.logInitialized
	summary.QuickDailyReady = f.enabled && f.quickDaily
	type step struct {
		step string
		done bool
	}
	firstUndone := func(steps []step) string {
		for _, s := range steps {
			if !s.done {
				return s.step
			}
		}
		return ""
	}
	summary.NextStep = firstUndone([]step{
		{SetupStepDataKey, f.dataKeyOK},
		{SetupStepE2EBaseURL, f.e2eReady},
		{SetupStepAuditAccount, f.account},
		{SetupStepFundAccount, f.funded},
		{SetupStepEnable, f.enabled},
		{SetupStepQuickDaily, f.quickDaily},
	})
	summary.DeepNextStep = firstUndone([]step{
		{SetupStepVendorKeys, f.haveSource},
		{SetupStepMethod, f.methodReady},
		{SetupStepLogKeys, f.logInitialized || f.logKeysOK},
		{SetupStepLogInit, f.logInitialized},
	})
	if summary.NextStep == "" && f.deepNeeded {
		summary.NextStep = summary.DeepNextStep
	}
	return summary
}

// setupHasSource reports whether root has a vendor key (sources) or any
// reference: a source a baseline can be registered from.
func setupHasSource(sources map[string]bool) (bool, error) {
	for _, configured := range sources {
		if configured {
			return true, nil
		}
	}
	var ids []int64
	err := model.DB.Model(&model.FpReference{}).Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// MethodSettingsChanged reports whether the current settings differ from
// the active method version v (activating would create a new version); true
// without an active version. ActivateMethod makes the same comparison.
func MethodSettingsChanged(v *model.FpMethodVersion) (bool, error) {
	if v == nil {
		return true, nil
	}
	current := CurrentMethodDefinition(nil)
	current.Version = v.Version
	canonical, err := CanonicalJSON(current)
	if err != nil {
		return false, err
	}
	return !bytes.Equal(canonical, []byte(v.Definition)), nil
}

// setupLogKeys reads this node's log key files (no database read).
func setupLogKeys(origin string) SetupLogKeys {
	keys := SetupLogKeys{Origin: origin, Errors: map[string]*common.Message{}}
	report := func(name string, err error) {
		var message *common.Message
		if errors.As(err, &message) {
			keys.Errors[name] = message
		} else {
			keys.Errors[name] = common.NewMessage("Internal Server Error!")
		}
	}
	signer, err := LoadLogSigner(false)
	switch {
	case err != nil:
		report("signer", err)
	case signer != nil:
		keys.SignerOK = true
		if origin == "" {
			keys.Origin = signer.Origin
		} else if signer.Origin != origin {
			keys.SignerOK = false
			keys.Errors["signer"] = errLogOriginMismatch(signer.Origin, origin)
		}
	}
	anchor, err := LoadAnchorSigner()
	switch {
	case err != nil:
		report("anchor", err)
	case anchor != nil:
		keys.AnchorOK = true
	}
	return keys
}

// setupSummaryOf derives the readiness and next step from what the caller
// already read; it reads the account's user row and the vendor keys (and,
// without any vendor key, whether a reference exists).
func setupSummaryOf(s *operation_setting.FingerprintSetting, deps Deps, account *model.FpAuditAccount,
	method OverviewMethod, logInitialized, deepNeeded bool) (setupSummary, error) {
	_, keyErr := DataKey()
	e2eValid := deps.E2ELabOrigin != "" || s.E2EBaseURL != "" && operation_setting.ValidateFingerprintE2EBaseURL(s.E2EBaseURL) == nil
	quota := 0
	if account != nil {
		user, err := model.GetUserById(account.UserId, false)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return setupSummary{}, err
		}
		if user != nil {
			quota = user.Quota
		}
	}
	sources, err := StoredVendorKeySources()
	if err != nil {
		return setupSummary{}, err
	}
	haveSource, err := setupHasSource(sources)
	if err != nil {
		return setupSummary{}, err
	}
	logKeys := setupLogKeys("")
	return summarizeSetup(setupFacts{
		dataKeyOK: keyErr == nil, e2eReady: e2eValid, account: account != nil, funded: quota > 0, haveSource: haveSource,
		methodReady: method.ActiveVersion != "" && method.HasAuditSuite, logKeysOK: logKeys.SignerOK && logKeys.AnchorOK,
		logInitialized: logInitialized, enabled: s.Enabled, quickDaily: s.QuickCheckEnabled, deepNeeded: deepNeeded,
	}), nil
}

// BuildSetupStatus reads the setup view: a handful of reads and
// local file checks, never cached.
func BuildSetupStatus(ctx context.Context) (SetupStatus, error) {
	s := operation_setting.GetFingerprintSetting()
	deps := CurrentDeps()
	st := SetupStatus{Node: common.NodeName, VendorKeys: map[string]bool{}, Enabled: s.Enabled, QuickCheckEnabled: s.QuickCheckEnabled}

	// The data key of this node.
	_, keyErr := DataKey()
	st.DataKey.OK = keyErr == nil
	switch {
	case strings.TrimSpace(os.Getenv(DataKeyEnv)) != "":
		st.DataKey.Source = "env"
	case common.CryptoSecretFromEnv && common.CryptoSecret != "":
		st.DataKey.Source = "crypto_secret"
	}
	var keyMessage *common.Message
	if errors.As(keyErr, &keyMessage) {
		st.DataKey.Error = keyMessage
	}

	// The site address.
	st.E2E.BaseURL = s.E2EBaseURL
	st.E2E.Valid = s.E2EBaseURL != "" && operation_setting.ValidateFingerprintE2EBaseURL(s.E2EBaseURL) == nil
	st.E2E.LabOverride = deps.E2ELabOrigin != ""
	if target, err := ResolveE2ETarget(s, deps); err == nil {
		st.E2E.Policy = string(target.Policy)
	}
	if address := strings.TrimRight(system_setting.ServerAddress, "/"); operation_setting.ValidateFingerprintE2EBaseURL(address) == nil &&
		strings.HasPrefix(address, "https://") {
		st.E2E.Suggested = address
	}

	caps := CurrentBudgetCaps(s)
	st.Budgets = SetupBudgets{Unit: caps.Unit, E2EUSD: s.DailyE2EUSDBudget, ReferenceUSD: s.DailyReferenceUSDBudget,
		QuickUSD: s.QuickCheckDailyUSDBudget, RegistrationMaxUSD: s.RegistrationMaxUSD}

	// The default group's audit account.
	account, err := model.GetActiveFpAuditAccount(auditDefaultGroup)
	if err != nil {
		return st, err
	}
	st.AuditAccount = SetupAuditAccount{Group: auditDefaultGroup, LowBalanceQuota: s.E2ELowBalanceQuota}
	tokenReadable := true
	if account != nil {
		st.AuditAccount.Exists, st.AuditAccount.Id, st.AuditAccount.UserId = true, account.Id, account.UserId
		st.AuditAccount.LastCheckStatus = account.LastCheckStatus
		user, err := model.GetUserById(account.UserId, false)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return st, err
		}
		if user != nil {
			st.AuditAccount.Username, st.AuditAccount.Quota = user.Username, user.Quota
		}
		if account.TokenKeyEnc != "" && keyErr == nil {
			_, openErr := Open(account.TokenKeyEnc)
			tokenReadable = openErr == nil
		}
	}

	// Vendor keys (sealed; readable when this node's data key opens them).
	views, err := ListVendorKeyViews()
	if err != nil {
		return st, err
	}
	for _, v := range views {
		st.VendorKeys[v.Source] = v.Configured
	}
	st.DataKey.VendorKeysReadable = VendorKeysReadable(views) && tokenReadable

	// The method.
	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return st, err
	}
	method := OverviewMethod{}
	if version != nil {
		def, err := LoadMethodDefinition(version)
		if err != nil {
			return st, err
		}
		method = OverviewMethod{ActiveVersion: version.Version, HasAuditSuite: def.Suite.Audit != nil}
	}
	st.Method.ActiveVersion, st.Method.HasAuditSuite = method.ActiveVersion, method.HasAuditSuite
	if st.Method.SettingsChanged, err = MethodSettingsChanged(version); err != nil {
		return st, err
	}
	counts, err := model.CountFpBaselinesByStatus([]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return st, err
	}
	st.Method.Baselines = counts[model.FpBaselineStatusActive] + counts[model.FpBaselineStatusStale]

	// The log and its key files.
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return st, err
	}
	origin := ""
	if state != nil {
		st.Log.Initialized, st.Log.TreeSize, origin = true, state.TreeSize, state.Origin
	}
	st.LogKeys = setupLogKeys(origin)

	if err := ctx.Err(); err != nil {
		return st, err
	}
	if st.NoticesReachable, err = rootNoticesReachable(); err != nil {
		return st, err
	}

	if st.HaveSource, err = setupHasSource(st.VendorKeys); err != nil {
		return st, err
	}
	deepNeeded, err := model.HasFpDeepAuditTargets()
	if err != nil {
		return st, err
	}
	summary := summarizeSetup(setupFacts{
		dataKeyOK: st.DataKey.OK, e2eReady: st.E2E.Valid || st.E2E.LabOverride, account: account != nil,
		funded: st.AuditAccount.Quota > 0, haveSource: st.HaveSource,
		methodReady: method.ActiveVersion != "" && method.HasAuditSuite, logKeysOK: st.LogKeys.SignerOK && st.LogKeys.AnchorOK,
		logInitialized: st.Log.Initialized, enabled: s.Enabled, quickDaily: s.QuickCheckEnabled, deepNeeded: deepNeeded,
	})
	st.QuickReady, st.AuditReady, st.NextStep = summary.QuickReady, summary.AuditReady, summary.NextStep
	st.QuickDailyReady, st.DeepNeeded, st.DeepNextStep = summary.QuickDailyReady, summary.DeepNeeded, summary.DeepNextStep
	return st, nil
}
