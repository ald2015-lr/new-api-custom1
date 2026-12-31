package controller

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/note"
	"gorm.io/gorm"
)

func TestSystemTaskListFiltersAndPaginationResponse(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	previousDB := model.DB
	model.DB = db
	t.Cleanup(func() {
		model.DB = previousDB
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}))
	require.NoError(t, db.Create(&[]model.SystemTask{
		{TaskID: "older", Type: model.SystemTaskTypeModelUpdate, Status: model.SystemTaskStatusFailed},
		{TaskID: "newer", Type: model.SystemTaskTypeModelUpdate, Status: model.SystemTaskStatusFailed},
		{TaskID: "other-status", Type: model.SystemTaskTypeModelUpdate, Status: model.SystemTaskStatusSucceeded},
		{TaskID: "other-type", Type: model.SystemTaskTypeChannelTest, Status: model.SystemTaskStatusFailed},
	}).Error)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/system-task/list?scope=history&type=model_update&status=failed&offset=1&limit=1", nil)
	ListSystemTasks(c)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool                       `json:"success"`
		Total   int64                      `json:"total"`
		Data    []model.SystemTaskResponse `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.EqualValues(t, 2, response.Total)
	require.Len(t, response.Data, 1)
	assert.Equal(t, "older", response.Data[0].TaskID)
}

func TestSystemTaskInvalidFiltersAreRejected(t *testing.T) {
	for _, tc := range []struct {
		query   string
		handler gin.HandlerFunc
	}{
		{"?scope=invalid", ListSystemTasks},
		{"?status=unknown", ListSystemTasks},
		{"?offset=-1", ListSystemTasks},
		{"?limit=invalid", ListSystemTasks},
		{"?status=unknown", DeleteSystemTaskHistory},
		{"?scope=invalid", DeleteSystemTaskHistory},
	} {
		t.Run(tc.query, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			tc.handler(c)
			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.JSONEq(t, `{"success":false,"message":"invalid system task filters"}`, recorder.Body.String())
		})
	}
}

// TestFingerprintAuditHandlers checks the fingerprint system task wiring
// (dr §17, dx §4.1, dp §11.1, dt §6-§8): the registered task types, the
// lab origin of the Deps literal, and on each database the schedule, a
// panicking tick, the audit group check, the channel candidates and the
// tasks queued after log genesis.
func TestFingerprintAuditHandlers(t *testing.T) {
	handlers := map[string]service.SystemTaskHandler{}
	scheduled := map[string]bool{}
	for _, h := range fingerprintSystemTaskHandlers() {
		handlers[h.Type()] = h
		_, scheduled[h.Type()] = h.(service.ScheduledSystemTaskHandler)
	}
	// The manual tasks run only from an administrator's request; phase 5's
	// fingerprint_sentinel is not registered.
	assert.Equal(t, map[string]bool{
		model.SystemTaskTypeFingerprintRegister:       false,
		model.SystemTaskTypeFingerprintFraming:        false,
		model.SystemTaskTypeFingerprintE2E:            true,
		model.SystemTaskTypeFingerprintConfirm:        true,
		model.SystemTaskTypeFingerprintChannelDiag:    true,
		model.SystemTaskTypeFingerprintReference:      true,
		model.SystemTaskTypeFingerprintMaintenance:    true,
		model.SystemTaskTypeFingerprintLogCheckpoint:  true,
		model.SystemTaskTypeFingerprintLogAnchor:      true,
		model.SystemTaskTypeFingerprintBatchLifecycle: true,
		model.SystemTaskTypeFingerprintPassive:        true,
		model.SystemTaskTypeFingerprintQuickCheck:     true,
	}, scheduled)

	t.Run("lab origin", func(t *testing.T) {
		public := &operation_setting.FingerprintSetting{E2EBaseURL: "https://api.example.com"}
		for _, tc := range []struct {
			env, origin string
			policy      fingerprint.OriginPolicy
		}{
			{"", "", fingerprint.OriginPolicyPublic},
			{" http://127.0.0.1:8080 ", "http://127.0.0.1:8080", fingerprint.OriginPolicyLab},
			{"http://lab.example.test/path", "", fingerprint.OriginPolicyPublic},
			{"http://169.254.169.254", "", fingerprint.OriginPolicyPublic},
		} {
			deps := fingerprintDeps(tc.env)
			assert.Equal(t, tc.origin, deps.E2ELabOrigin, tc.env)
			assert.NotNil(t, deps.Fillers, "the audits take their fillers from the filler corpora")
			target, err := fingerprint.ResolveE2ETarget(public, deps)
			require.NoError(t, err)
			assert.Equal(t, tc.policy, target.Policy, tc.env)
			client, err := deps.NewE2EClient(target)
			require.NoError(t, err)
			assert.NotNil(t, client)
		}
	})

	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			require.NoError(t, db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{},
				&model.FpMethodVersion{}, &model.FpReference{}, &model.FpBaseline{}, &model.FpProbeBatch{},
				&model.FpRun{}, &model.FpProbeResult{}, &model.FpPassiveStat{}, &model.FpModelStatus{},
				&model.FpIncident{}, &model.FpEvalResult{}, &model.FpSentinel{}, &model.FpLogEntry{},
				&model.FpLogHash{}, &model.FpCheckpoint{}, &model.FpAnchor{}, &model.FpRunner{},
				&model.FpLogState{}, &model.FpAuditAccount{}, &model.FpPassiveAlarm{}, &model.FpTokenFraming{},
				&model.FpAuditTarget{}, &model.FpRunRequest{}, &model.FpBudgetDay{}, &model.FpAdminNotice{},
				&model.FpFillerCorpus{}, &model.FpFillerItem{}, &model.Token{},
				&model.FpVendorKey{}, &model.FpQuickCheck{}, &model.FpRegistrationQueue{}))

			// The fingerprint caches are per process; a new database starts empty.
			resetCaches := func() {
				fingerprint.InvalidateConsoleCaches()
				fingerprint.InvalidatePublicModelSummaries()
				fingerprint.ResetBaselineDataCache()
			}
			resetCaches()
			t.Cleanup(resetCaches)

			// Every step moves the clock on by two minutes, past the cached
			// answers of the e2e schedule.
			const panicValue = "synthetic probe text 7f3a"
			var clock atomic.Int64
			var panicking atomic.Bool
			clock.Store(1_800_000_000)
			step := func() { clock.Add(120) }
			deps := fingerprintDeps("")
			deps.Now = func() time.Time {
				if panicking.Load() {
					panic(panicValue)
				}
				return time.Unix(clock.Load(), 0)
			}
			fingerprint.Configure(deps)
			t.Cleanup(func() { fingerprint.Configure(fingerprint.Deps{}) })
			setFeature := func(enabled bool) {
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
					operation_setting.FingerprintOptionKeyPrefix + "enabled": strconv.FormatBool(enabled)}))
			}
			t.Cleanup(func() { setFeature(false) })
			schedule := func() (map[string]bool, map[string]time.Duration) {
				step()
				enabled, intervals := map[string]bool{}, map[string]time.Duration{}
				for taskType, h := range handlers {
					if s, ok := h.(service.ScheduledSystemTaskHandler); ok {
						enabled[taskType], intervals[taskType] = s.Enabled(), s.Interval()
					}
				}
				return enabled, intervals
			}

			t.Run("schedule", func(t *testing.T) {
				setFeature(false)
				enabled, _ := schedule()
				for taskType, on := range enabled {
					assert.False(t, on, "%s runs with audits disabled and no log", taskType)
				}
				// Quick checks are on by default, but scheduled ones also need the
				// master switch: a site name alone starts nothing.
				quickTarget := &model.FpAuditTarget{ModelKey: "synthetic-quick-model", QuickCheck: true}
				require.NoError(t, model.CreateFpAuditTarget(quickTarget))
				enabled, _ = schedule()
				assert.False(t, enabled[model.SystemTaskTypeFingerprintQuickCheck], "the master switch is off")
				require.NoError(t, model.DeleteFpAuditTarget(quickTarget.Id))

				setFeature(true)
				idle := map[string]bool{
					model.SystemTaskTypeFingerprintE2E: false, model.SystemTaskTypeFingerprintConfirm: false,
					model.SystemTaskTypeFingerprintChannelDiag: false, model.SystemTaskTypeFingerprintReference: true,
					model.SystemTaskTypeFingerprintMaintenance: true, model.SystemTaskTypeFingerprintPassive: true,
					model.SystemTaskTypeFingerprintLogCheckpoint: false, model.SystemTaskTypeFingerprintLogAnchor: false,
					model.SystemTaskTypeFingerprintBatchLifecycle: false, model.SystemTaskTypeFingerprintQuickCheck: false,
				}
				enabled, intervals := schedule()
				assert.Equal(t, idle, enabled)
				assert.Equal(t, 10*time.Minute, intervals[model.SystemTaskTypeFingerprintE2E])
				assert.Equal(t, time.Hour, intervals[model.SystemTaskTypeFingerprintReference])
				assert.Equal(t, 15*time.Second, intervals[model.SystemTaskTypeFingerprintConfirm])
				assert.Equal(t, time.Hour, intervals[model.SystemTaskTypeFingerprintLogAnchor])

				// A manual audit of a disabled target is due within a minute:
				// the e2e task runs, every 15 s. With both switches on, a site
				// name also starts the scheduled quick checks.
				target := &model.FpAuditTarget{ModelKey: "synthetic-model", AuditGroup: "default"}
				require.NoError(t, model.CreateFpAuditTarget(target))
				_, err := fingerprint.EnqueueManualAudit(target.Id, 0)
				require.NoError(t, err)
				idle[model.SystemTaskTypeFingerprintE2E] = true
				idle[model.SystemTaskTypeFingerprintQuickCheck] = true
				enabled, intervals = schedule()
				assert.Equal(t, idle, enabled)
				assert.Equal(t, 15*time.Second, intervals[model.SystemTaskTypeFingerprintE2E])
			})

			t.Run("panicking tick", func(t *testing.T) {
				// A due manual audit, which a tick would start.
				setFeature(true)
				target := &model.FpAuditTarget{ModelKey: "synthetic-panic-model", AuditGroup: "default"}
				require.NoError(t, model.CreateFpAuditTarget(target))
				_, err := fingerprint.EnqueueManualAudit(target.Id, 0)
				require.NoError(t, err)
				step()
				var runs []model.FpRun
				require.NoError(t, db.Order("id").Find(&runs).Error)
				require.NotEmpty(t, runs)
				task, err := model.CreateSystemTask(model.SystemTaskTypeFingerprintE2E, nil, nil)
				require.NoError(t, err)
				claimed, ok, err := model.ClaimSystemTask(task.ID, task.Type, "fingerprint-test-runner", common.GetTimestamp()+600)
				require.NoError(t, err)
				require.True(t, ok)

				var output bytes.Buffer
				common.LogWriterMu.Lock()
				previousWriter := gin.DefaultErrorWriter
				gin.DefaultErrorWriter = &output
				common.LogWriterMu.Unlock()
				t.Cleanup(func() {
					common.LogWriterMu.Lock()
					gin.DefaultErrorWriter = previousWriter
					common.LogWriterMu.Unlock()
				})
				panicking.Store(true)
				handlers[model.SystemTaskTypeFingerprintE2E].Run(context.Background(), claimed, "fingerprint-test-runner")
				panicking.Store(false)

				finished, err := model.GetSystemTaskByTaskID(task.TaskID)
				require.NoError(t, err)
				assert.Equal(t, model.SystemTaskStatusFailed, finished.Status)
				assert.Equal(t, "The fingerprint task stopped because of an internal error", finished.Error)
				var after []model.FpRun
				require.NoError(t, db.Order("id").Find(&after).Error)
				assert.Equal(t, runs, after, "the run rows are left for the next tick")
				assert.Contains(t, output.String(), "fingerprint task fingerprint_e2e_audit panicked: string")
				assert.NotContains(t, output.String(), panicValue, "the panic value is never logged")
			})

			t.Run("audit group and channel candidates", func(t *testing.T) {
				previousRatios := ratio_setting.GroupRatio2JSONString()
				previousUsable := setting.UserUsableGroups2JSONString()
				previousAuto := setting.AutoGroups2JsonString()
				specialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
				previousSpecial := specialGroups.ReadAll()
				t.Cleanup(func() {
					require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousRatios))
					require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsable))
					require.NoError(t, setting.UpdateAutoGroupsByJsonString(previousAuto))
					specialGroups.Clear()
					specialGroups.AddAll(previousSpecial)
				})
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"other":1,"leaky":1,"fp_reference":1}`))
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","auto":"Auto"}`))
				require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default"]`))
				specialGroups.Clear()
				specialGroups.Set("default", map[string]string{"+:vip": "VIP"})
				specialGroups.Set("leaky", map[string]string{"+:fp_reference": "Reference"})

				for _, tc := range []struct {
					userGroup, tokenGroup, refusal string
				}{
					{"default", "", ""},
					{"default", "auto", ""},
					{"missing", "", "Group {{group}} does not exist"},
					{"fp_reference", "", "Group {{group}} can use the reference group and cannot be audited"},
					{"leaky", "auto", "Group {{group}} can use the reference group and cannot be audited"},
				} {
					err := deps.AuditGroupCheck(tc.userGroup, tc.tokenGroup)
					if tc.refusal == "" {
						assert.NoError(t, err, tc.userGroup)
						continue
					}
					var message *common.Message
					require.ErrorAs(t, err, &message, tc.userGroup)
					assert.Equal(t, tc.refusal, message.Key)
					assert.Equal(t, map[string]any{"group": tc.userGroup}, message.Params)
				}

				for _, ch := range []model.Channel{
					{Id: 1, Name: "default", Group: "default", Status: common.ChannelStatusEnabled},
					{Id: 2, Name: "vip", Group: "vip", Status: common.ChannelStatusEnabled},
					{Id: 3, Name: "disabled", Group: "default", Status: common.ChannelStatusManuallyDisabled},
					{Id: 4, Name: "shared with the reference group", Group: "default,fp_reference", Status: common.ChannelStatusEnabled},
					{Id: 5, Name: "reference", Group: "fp_reference", Status: common.ChannelStatusEnabled},
					{Id: 6, Name: "other group", Group: "other", Status: common.ChannelStatusEnabled},
					{Id: 7, Name: "other model", Group: "default", Status: common.ChannelStatusEnabled},
					{Id: 8, Name: "disabled ability", Group: "default", Status: common.ChannelStatusEnabled},
				} {
					ch.Type, ch.Key, ch.Models = 1, "synthetic-key", "synthetic-model"
					require.NoError(t, db.Create(&ch).Error)
				}
				priority := func(p int64) *int64 { return &p }
				require.NoError(t, db.Create(&[]model.Ability{
					{Group: "default", Model: "synthetic-model", ChannelId: 1, Enabled: true, Priority: priority(5), Weight: 2},
					{Group: "vip", Model: "synthetic-model", ChannelId: 2, Enabled: true, Priority: priority(1), Weight: 7},
					{Group: "default", Model: "synthetic-model", ChannelId: 3, Enabled: true, Priority: priority(9)},
					{Group: "default", Model: "synthetic-model", ChannelId: 4, Enabled: true, Priority: priority(9)},
					{Group: "fp_reference", Model: "synthetic-model", ChannelId: 5, Enabled: true, Priority: priority(9)},
					{Group: "other", Model: "synthetic-model", ChannelId: 6, Enabled: true, Priority: priority(9)},
					{Group: "default", Model: "another-model", ChannelId: 7, Enabled: true, Priority: priority(9)},
					{Group: "default", Model: "synthetic-model", ChannelId: 8, Enabled: false, Priority: priority(9)},
				}).Error)
				candidates, err := deps.ChannelCandidates("default", "synthetic-model")
				require.NoError(t, err)
				assert.ElementsMatch(t, []fingerprint.ChannelCandidate{
					{ID: 1, Type: 1, Priority: 5, Weight: 2},
					{ID: 2, Type: 1, Priority: 1, Weight: 7},
				}, candidates)
				// Group other can use itself and, through auto, default; vip is
				// usable only by default.
				candidates, err = deps.ChannelCandidates("other", "synthetic-model")
				require.NoError(t, err)
				assert.ElementsMatch(t, []fingerprint.ChannelCandidate{
					{ID: 1, Type: 1, Priority: 5, Weight: 2},
					{ID: 6, Type: 1, Priority: 9},
				}, candidates)
			})

			t.Run("log genesis", func(t *testing.T) {
				setFingerprintLogTestKeys(t, 0x11)
				setFeature(true)

				// Before genesis the log tasks are off, an answer the schedule
				// keeps for a minute; genesis drops it at once.
				checkpoint := handlers[model.SystemTaskTypeFingerprintLogCheckpoint].(service.ScheduledSystemTaskHandler)
				require.False(t, checkpoint.Enabled())
				_, err := initFingerprintLog(context.Background())
				require.NoError(t, err)
				assert.True(t, checkpoint.Enabled(), "enabled right after genesis, at the same clock")
				for _, taskType := range []string{model.SystemTaskTypeFingerprintLogCheckpoint,
					model.SystemTaskTypeFingerprintLogAnchor, model.SystemTaskTypeFingerprintBatchLifecycle} {
					queued, err := model.GetActiveSystemTask(taskType)
					require.NoError(t, err)
					require.NotNil(t, queued, taskType)
					assert.Equal(t, model.SystemTaskStatusPending, queued.Status, taskType)
				}
				// The log tasks run once the log exists, with audits disabled too.
				setFeature(false)
				enabled, _ := schedule()
				assert.True(t, enabled[model.SystemTaskTypeFingerprintLogCheckpoint])
				assert.True(t, enabled[model.SystemTaskTypeFingerprintLogAnchor])
				assert.True(t, enabled[model.SystemTaskTypeFingerprintBatchLifecycle])
				assert.False(t, enabled[model.SystemTaskTypeFingerprintE2E])
			})

			t.Run("admin handlers", func(t *testing.T) {
				// Run alone, the subtest makes the log itself, with the keys
				// of the log genesis subtest.
				initialized, err := fingerprint.LogInitialized()
				require.NoError(t, err)
				if !initialized {
					setFingerprintLogTestKeys(t, 0x11)
					setFeature(true)
					_, err := initFingerprintLog(context.Background())
					require.NoError(t, err)
				}
				// A new anchor key, so set_anchor_key has a change to log.
				setFingerprintLogTestKeys(t, 0x22)
				root := &model.User{Username: "fp-handler-root", Password: "password-placeholder", Role: common.RoleRootUser,
					Status: common.UserStatusEnabled, Group: "default", AffCode: "fp-handler-root"}
				require.NoError(t, db.Create(root).Error)
				type reply struct {
					Success       bool           `json:"success"`
					Message       string         `json:"message"`
					MessageKey    string         `json:"message_key"`
					MessageParams map[string]any `json:"message_params"`
					Data          map[string]any `json:"data"`
				}
				serve := func(handler gin.HandlerFunc, method, target, body string, params gin.Params) (*httptest.ResponseRecorder, reply) {
					t.Helper()
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(method, target, strings.NewReader(body))
					c.Request.Header.Set("Content-Type", "application/json")
					c.Params = params
					c.Set("id", root.Id)
					c.Set("role", common.RoleRootUser)
					c.Set("username", root.Username)
					handler(c)
					require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
					var r reply
					require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &r))
					return recorder, r
				}
				call := func(handler gin.HandlerFunc, method, body string, id int64) reply {
					t.Helper()
					var params gin.Params
					if id != 0 {
						params = gin.Params{{Key: "id", Value: strconv.FormatInt(id, 10)}}
					}
					_, r := serve(handler, method, "/api/fingerprints/admin", body, params)
					return r
				}
				lastAudit := func(action string) model.AuditLog {
					t.Helper()
					var audit model.AuditLog
					require.NoError(t, model.LOG_DB.Where("action = ?", action).Last(&audit).Error)
					require.NotNil(t, audit.Other.Op)
					return audit
				}
				param := func(audit model.AuditLog, name string) string {
					t.Helper()
					value, err := common.Marshal(audit.Other.Op.Params[name])
					require.NoError(t, err)
					return string(value)
				}
				countAudits := func(action string) int64 {
					t.Helper()
					var n int64
					require.NoError(t, model.LOG_DB.Model(&model.AuditLog{}).Where("action = ?", action).Count(&n).Error)
					return n
				}

				// A log key change is an operation audit naming the action
				// and the public key id; a refused one records nothing.
				refused := call(ChangeFingerprintLogKeys, http.MethodPost, `{"action":"drop_everything"}`, 0)
				assert.Equal(t, [2]any{false, "Log key action {{action}} is not supported"}, [2]any{refused.Success, refused.MessageKey})
				assert.Zero(t, countAudits("fingerprint.log_keys"))
				changed := call(ChangeFingerprintLogKeys, http.MethodPost, `{"action":"set_anchor_key"}`, 0)
				require.True(t, changed.Success, changed.MessageKey)
				anchor, err := fingerprint.LoadAnchorSigner()
				require.NoError(t, err)
				audit := lastAudit("fingerprint.log_keys")
				assert.Equal(t, [4]any{root.Id, "Changed transparency log keys: set_anchor_key", `"set_anchor_key"`, `"` + anchor.KeyID + `"`},
					[4]any{audit.UserId, audit.Content, param(audit, "action"), param(audit, "key_id")})

				// A log key rotation: add_log_key and, after a checkpoint
				// both keys sign, retire_log_key name the key that signs
				// from now on by its public id (the hash of its vkey). The
				// rows hold exactly the action and that id, never key
				// material.
				oldSigningKey := os.Getenv(fingerprint.EnvLogSigningKey)
				newSigningKey, newVKey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{2}, 32)), "log.example.test/fingerprint-log")
				require.NoError(t, err)
				t.Setenv(fingerprint.EnvLogPreviousSigningKey, oldSigningKey)
				t.Setenv(fingerprint.EnvLogSigningKey, newSigningKey)
				newKeyID := strings.Split(newVKey, "+")[1]
				for _, action := range []string{"add_log_key", "retire_log_key"} {
					if action == "retire_log_key" {
						_, err := fingerprint.SignCheckpoint(context.Background())
						require.NoError(t, err)
					}
					changed := call(ChangeFingerprintLogKeys, http.MethodPost, `{"action":"`+action+`","reason":"scheduled"}`, 0)
					require.True(t, changed.Success, changed.MessageKey)
					audit := lastAudit("fingerprint.log_keys")
					params, err := common.Marshal(audit.Other.Op.Params)
					require.NoError(t, err)
					assert.JSONEq(t, `{"action":"`+action+`","key_id":"`+newKeyID+`"}`, string(params), action)
					assert.Equal(t, "Changed transparency log keys: "+action, audit.Content)
				}
				var keyAudits []model.AuditLog
				require.NoError(t, model.LOG_DB.Where("action = ?", "fingerprint.log_keys").Find(&keyAudits).Error)
				require.Len(t, keyAudits, 3)
				stored, err := common.Marshal(keyAudits)
				require.NoError(t, err)
				for _, secret := range []string{oldSigningKey, newSigningKey, "PRIVATE", os.Getenv(fingerprint.EnvAnchorKey), os.Getenv(fingerprint.DataKeyEnv)} {
					assert.NotContains(t, string(stored), secret)
				}

				logSize := func() int64 {
					t.Helper()
					size, _, err := fingerprint.LogTreeHead()
					require.NoError(t, err)
					return size
				}

				// An annotation names its target: a missing or null target
				// is refused, never taken as the genesis entry.
				before := logSize()
				for _, body := range []string{`{"note":"Synthetic note"}`, `{"target_log_index":null,"note":"Synthetic note"}`} {
					r := call(AddFingerprintLogAnnotation, http.MethodPost, body, 0)
					assert.Equal(t, [2]any{false, "Invalid parameters"}, [2]any{r.Success, r.MessageKey}, body)
				}
				assert.Equal(t, before, logSize())
				r := call(AddFingerprintLogAnnotation, http.MethodPost, `{"target_log_index":0,"note":"Synthetic note"}`, 0)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, before+1, logSize())

				// A batch id is bounded before any lookup.
				for batchID, key := range map[string]string{
					strings.Repeat("b", 65): "Invalid parameters",
					"synthetic-batch":       "Probe batch {{batch_id}} is not a draft",
				} {
					_, r := serve(DiscardFingerprintBatch, http.MethodPost, "/api/fingerprints/admin", ``, gin.Params{{Key: "batch_id", Value: batchID}})
					assert.Equal(t, [2]any{false, key}, [2]any{r.Success, r.MessageKey}, batchID)
				}

				// Root's spot check of a draft LINEUP batch answers its
				// decrypted sessions; neither it, nor a refusal, nor the
				// decision may be cached (cx §6.1).
				sessions := make([]fingerprint.LineupSession, 3)
				for i := range sessions {
					s := fingerprint.LineupSession{ID: fingerprint.NewProbeItemID(), Lang: "en", Topic: fmt.Sprintf("Synthetic garden plan %d", i)}
					for turn := 1; turn <= 4; turn++ {
						s.Turns = append(s.Turns, fingerprint.LineupTurn{User: fmt.Sprintf("Step %d of synthetic garden plan %d, please.", turn, i),
							Assistant: fmt.Sprintf("Here is step %d of synthetic garden plan %d.", turn, i)})
					}
					s.Turns[3].Assistant = ""
					sessions[i] = s
				}
				draft, _, err := fingerprint.BuildBatch("synthetic-review-model", "v1", sessions)
				require.NoError(t, err)
				require.NoError(t, model.CreateFpProbeBatch(model.DB, draft))
				reviewed := gin.Params{{Key: "batch_id", Value: draft.BatchId}}
				recorder, review := serve(GetFingerprintBatchReview, http.MethodGet, "/api/fingerprints/admin", ``, reviewed)
				require.True(t, review.Success, review.MessageKey)
				assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
				served, err := common.Marshal(review.Data["sessions"])
				require.NoError(t, err)
				want, err := common.Marshal(sessions)
				require.NoError(t, err)
				assert.JSONEq(t, string(want), string(served))
				recorder, review = serve(GetFingerprintBatchReview, http.MethodGet, "/api/fingerprints/admin", ``, gin.Params{{Key: "batch_id", Value: "synthetic-batch"}})
				assert.Equal(t, [2]any{false, "Probe batch {{batch_id}} is not a LINEUP batch awaiting review"}, [2]any{review.Success, review.MessageKey})
				assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
				recorder, review = serve(ReviewFingerprintBatch, http.MethodPost, "/api/fingerprints/admin", `{"approve":true}`, reviewed)
				require.True(t, review.Success, review.MessageKey)
				assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))

				// Filler corpora: the list carries no item text; the spot
				// check is never cached and refuses a malformed id, a body
				// without approve and an unknown member; only an active
				// corpus retires; a plan refuses an unknown member and bad
				// shares.
				sealed, err := fingerprint.Seal([]byte(`{"l":"en","s":"","u":"Synthetic filler request about a garden plan."}`))
				require.NoError(t, err)
				require.NoError(t, model.CreateFpFillerCorpusTx(model.DB, &model.FpFillerCorpus{CorpusId: "filler-0123456789ab",
					Status: model.FpFillerStatusDraft, ItemCount: 1, Languages: `{"en":1}`}))
				require.NoError(t, model.InsertFpFillerItemsTx(model.DB, []model.FpFillerItem{{CorpusId: "filler-0123456789ab", Digest: "0123456789abcdef", Content: sealed}}))
				recorder, fillerListed := serve(ListFingerprintFillers, http.MethodGet, "/api/fingerprints/admin/fillers", ``, nil)
				require.True(t, fillerListed.Success, fillerListed.MessageKey)
				assert.NotContains(t, recorder.Body.String(), "Synthetic filler request")
				assert.Contains(t, recorder.Body.String(), `"corpus_id":"filler-0123456789ab"`)
				corpusParam := gin.Params{{Key: "corpus_id", Value: "filler-0123456789ab"}}
				recorder, fillerReview := serve(GetFingerprintFillerReview, http.MethodGet, "/api/fingerprints/admin", ``, corpusParam)
				require.True(t, fillerReview.Success, fillerReview.MessageKey)
				assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
				assert.Contains(t, recorder.Body.String(), "Synthetic filler request", "root's spot check shows the items")
				for _, c := range []struct {
					handler gin.HandlerFunc
					body    string
					params  gin.Params
					key     string
				}{
					{GetFingerprintFillerReview, ``, gin.Params{{Key: "corpus_id", Value: "filler-XYZ"}}, "Invalid parameters"},
					{ReviewFingerprintFiller, `{}`, corpusParam, "Invalid parameters"},
					{ReviewFingerprintFiller, `{"approve":true,"drop":[]}`, corpusParam, "Invalid request parameters: {{error}}"},
					{RetireFingerprintFiller, ``, corpusParam, "Filler corpus {{id}} is not active"},
					{RetireFingerprintFiller, `{"now":true}`, corpusParam, "Invalid request parameters: {{error}}"},
					{RetireFingerprintFiller, ``, gin.Params{{Key: "corpus_id", Value: "filler-ffffffffffff"}}, "Filler corpus {{id}} was not found"},
					{PlanFingerprintFillerPool, `{"items":1000,"languages":{"en":1},"unknown":1}`, gin.Params{{Key: "id", Value: "1"}}, "Invalid request parameters: {{error}}"},
					{PlanFingerprintFillerPool, `{"items":1000,"languages":{"en":1},"plan_hash":"x"}`, gin.Params{{Key: "id", Value: "1"}}, "Invalid parameters"},
					{StartFingerprintFillerPool, `{"items":1000,"languages":{"en":1},"plan_hash":"short"}`, gin.Params{{Key: "id", Value: "1"}}, "Invalid parameters"},
				} {
					_, r := serve(c.handler, http.MethodPost, "/api/fingerprints/admin", c.body, c.params)
					assert.Equal(t, [2]any{false, c.key}, [2]any{r.Success, r.MessageKey}, c.body)
				}
				recorder, fillerDecided := serve(ReviewFingerprintFiller, http.MethodPost, "/api/fingerprints/admin", `{"approve":true}`, corpusParam)
				require.True(t, fillerDecided.Success, fillerDecided.MessageKey)
				assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
				_, fillerRetired := serve(RetireFingerprintFiller, http.MethodPost, "/api/fingerprints/admin", ``, corpusParam)
				require.True(t, fillerRetired.Success, fillerRetired.MessageKey)
				assert.Equal(t, model.FpFillerStatusRetired, fillerRetired.Data["status"])

				// The evaluation bundle: a download needs a model and a
				// method version and has no file headers when refused; an
				// upload is bounded (the request reader stops past one byte
				// over the limit, the import at the limit) and must be the
				// canonical bundle; a refused upload appends nothing.
				for target, key := range map[string]string{
					"/api/fingerprints/admin/evals/bundle?model=synthetic-stop-model":                                      "Invalid parameters",
					"/api/fingerprints/admin/evals/bundle?model=synthetic-stop-model&method_version=v9&checkpoint_size=-1": "Invalid parameters",
					"/api/fingerprints/admin/evals/bundle?model=synthetic-stop-model&method_version=v9":                    "Invalid parameters",
					"/api/fingerprints/admin/evals/bundle?model=synthetic-stop-model&method_version=v9&manifest=e30":       "No finished evaluation runs for model {{model}} under method version {{version}}",
				} {
					recorder, r := serve(GetFingerprintEvalBundle, http.MethodGet, target, ``, nil)
					assert.Equal(t, [2]any{false, key}, [2]any{r.Success, r.MessageKey}, target)
					assert.Empty(t, recorder.Header().Get("Content-Disposition"), target)
					assert.Empty(t, recorder.Header().Get("X-Fingerprint-Bundle-Sha256"), target)
				}
				before = logSize()
				for size, key := range map[int]string{
					fingerprint.EvalBundleMaxBytes:     "The evaluation bundle is not canonical JSON of schema fp-eval-bundle/v2",
					fingerprint.EvalBundleMaxBytes + 1: "The evaluation bundle is too large",
					fingerprint.EvalBundleMaxBytes + 2: "The evaluation bundle is too large",
				} {
					_, r := serve(ImportFingerprintEvalBundle, http.MethodPost, "/api/fingerprints/admin/evals/import", strings.Repeat("x", size), nil)
					assert.Equal(t, [2]any{false, key}, [2]any{r.Success, r.MessageKey}, size)
				}
				assert.Equal(t, before, logSize())

				// Target validation, and the baseline check of an enabled
				// target; a disabled target is saved without it.
				for body, key := range map[string]string{
					`{"model_key":"bad model","enabled":false}`:                                   "Model name {{model}} is invalid",
					`{"model_key":"synthetic-stop-model","family":"other"}`:                       "Vendor must be openai, anthropic or google",
					`{"model_key":"synthetic-stop-model","audit_protocol":"smtp"}`:                "Invalid parameters",
					`{"model_key":"synthetic-stop-model","audits_per_day":49}`:                    "Field {{field}} must be between {{min}} and {{max}}",
					`{"model_key":"synthetic-stop-model","audit_interval_days":31}`:               "Field {{field}} must be between {{min}} and {{max}}",
					`{"model_key":"synthetic-stop-model","audit_group":"default","enabled":true}`: "Model {{model}} has no baseline that can be audited",
					`{"model_key":"synthetic-stop-model","unknown_field":true}`:                   "Invalid request parameters: {{error}}",
					`{"model_key":"synthetic-stop-model","audit_group":"bad\u0001grp"}`:           "Invalid parameters",
				} {
					r := call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					assert.Equal(t, [2]any{false, key}, [2]any{r.Success, r.MessageKey}, body)
				}
				// A new site name gets the regular quick checks and no deep
				// comparison unless the request says otherwise.
				for body, want := range map[string][2]any{
					`{"model_key":"synthetic-quick-default"}`:                 {false, true},
					`{"model_key":"synthetic-quick-off","quick_check":false}`: {false, false},
					`{"model_key":"synthetic-deep-off","enabled":false}`:      {false, true},
				} {
					r := call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					require.True(t, r.Success, r.MessageKey)
					assert.Equal(t, want, [2]any{r.Data["enabled"], r.Data["quick_check"]}, body)
					require.True(t, call(DeleteFingerprintAuditTarget, http.MethodDelete, ``, int64(r.Data["id"].(float64))).Success)
				}
				created := call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"synthetic-stop-model","audit_group":"default","enabled":false}`, 0)
				require.True(t, created.Success, created.MessageKey)
				targetID := int64(created.Data["id"].(float64))
				assert.Equal(t, [2]any{"synthetic-stop-model", false}, [2]any{created.Data["public_name"], created.Data["enabled"]}, "the public name defaults to the model")
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":true}`, targetID)
				assert.Equal(t, [2]any{"Model {{model}} has no baseline that can be audited", map[string]any{"model": "synthetic-stop-model"}},
					[2]any{r.MessageKey, r.MessageParams})

				// Audits refuse to start while the feature is off, and a
				// LINEUP pool generation refuses to resume.
				setFeature(false)
				planHash := strings.Repeat("a", 64)
				lineupRun := &model.FpRun{Kind: model.FpRunKindLineupPool, ModelKey: "synthetic-stop-model", Status: model.FpRunStatusFailed,
					Progress: `{"plan_hash":"` + planHash + `","options":{"layers":["lineup"],"kbf_domains":[],"max_usd":1}}`, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(lineupRun))
				for name, start := range map[string]func() reply{
					"audit":   func() reply { return call(StartFingerprintAudit, http.MethodPost, `{}`, targetID) },
					"confirm": func() reply { return call(StartFingerprintConfirm, http.MethodPost, `{}`, targetID) },
					"channel": func() reply { return call(StartFingerprintChannelDiagnosis, http.MethodPost, `{}`, targetID) },
					"drift":   func() reply { return call(StartFingerprintDriftCheck, http.MethodPost, `{}`, 1) },
					"lineup": func() reply {
						return call(StartFingerprintLineupPool, http.MethodPost, `{"plan_hash":"`+planHash+`"}`, 1)
					},
					"lineup resume": func() reply { return call(ResumeFingerprintRegistration, http.MethodPost, `{}`, lineupRun.Id) },
				} {
					r := start()
					assert.Equal(t, [2]any{false, "Model fingerprint audits are disabled"}, [2]any{r.Success, r.MessageKey}, name)
				}
				var runs int64
				require.NoError(t, db.Model(&model.FpRun{}).Where("audit_target_id = ?", targetID).Count(&runs).Error)
				assert.Zero(t, runs, "a refused start queues nothing")
				registering, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
				require.NoError(t, err)
				assert.Nil(t, registering, "a refused resume queues nothing")

				// The run views say what queued a run and why it ended: a
				// confirm cancelled at its start because the audit account
				// had no balance, and the drift check of a review re-check.
				unfunded := &model.FpRun{Kind: model.FpRunKindConfirm, Path: model.FpPathE2E, ModelKey: "synthetic-stop-model",
					Status: model.FpRunStatusCancelled, TriggerKind: model.FpTriggerReject, TriggerRef: "fp_runs:7", ConfirmOf: 7,
					DecisionReason: fingerprint.AuditStopAccountUnfunded, LogIndex: model.FpLogIndexNone}
				recheck := &model.FpRun{Kind: model.FpRunKindDrift, Path: model.FpPathReference, ModelKey: "synthetic-stop-model",
					Status: model.FpRunStatusPending, TriggerKind: model.FpTriggerReviewRecheck, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(unfunded))
				require.NoError(t, model.CreateFpRun(recheck))
				r = call(GetFingerprintRun, http.MethodGet, ``, unfunded.Id)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [5]any{model.FpRunStatusCancelled, model.FpTriggerReject, "fp_runs:7", float64(7), "audit_account_unfunded"},
					[5]any{r.Data["status"], r.Data["trigger_kind"], r.Data["trigger_ref"], r.Data["confirm_of"], r.Data["decision_reason"]})
				_, r = serve(ListFingerprintRuns, http.MethodGet, "/api/fingerprints/admin/runs?kind=drift", ``, nil)
				require.True(t, r.Success, r.MessageKey)
				items, ok := r.Data["items"].([]any)
				require.True(t, ok, r.Data)
				require.Len(t, items, 1)
				listed, ok := items[0].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, [3]any{float64(recheck.Id), "review_recheck", ""}, [3]any{listed["id"], listed["trigger_kind"], listed["decision_reason"]})

				// A framing measurement serves passive statistics only, and
				// only an OpenAI reference has a token framing.
				framingRef := &model.FpReference{ModelKey: "synthetic-framing-model", SourceType: "official", Vendor: "anthropic", Enabled: true}
				require.NoError(t, db.Create(framingRef).Error)
				prefix := operation_setting.FingerprintOptionKeyPrefix
				t.Cleanup(func() {
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "passive_sample_rate": "0.05"}))
				})
				for _, state := range []struct{ enabled, rate string }{{"false", "0.05"}, {"true", "0"}} {
					setFeature(state.enabled == "true")
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "passive_sample_rate": state.rate}))
					r := call(StartFingerprintFraming, http.MethodPost, `{"plan_hash":"`+planHash+`"}`, framingRef.Id)
					assert.Equal(t, [2]any{false, "Passive statistics are disabled"}, [2]any{r.Success, r.MessageKey}, state)
				}
				setFeature(false)
				r = call(GetFingerprintFraming, http.MethodGet, ``, framingRef.Id)
				assert.Equal(t, [2]any{false, "The token framing of this reference is not available"}, [2]any{r.Success, r.MessageKey})

				// Stopping the audits of a model with a public state
				// annotates its last state entry; a model without one, or a
				// disabled target, appends nothing.
				enable := func(id int64) {
					t.Helper()
					require.NoError(t, model.UpdateFpAuditTarget(id, map[string]any{"enabled": true}))
				}
				enable(targetID)
				before = logSize()
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":false}`, targetID)
				assert.Equal(t, [3]any{true, "", false}, [3]any{r.Success, r.MessageKey, r.Data["enabled"]}, "no public state yet")
				assert.Equal(t, before, logSize())
				status := &model.FpModelStatus{ModelKey: "synthetic-stop-model", Path: "e2e", State: "ok"}
				require.NoError(t, db.Create(status).Error)
				require.NoError(t, db.Model(status).Update("state_log_index", before-1).Error)
				for _, stop := range []struct {
					name    string
					handler gin.HandlerFunc
					method  string
					body    string
				}{
					{"disable", UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":false}`},
					{"delete", DeleteFingerprintAuditTarget, http.MethodDelete, ``},
				} {
					enable(targetID)
					r = call(stop.handler, stop.method, stop.body, targetID)
					assert.Equal(t, [2]any{true, "Audits of this model were stopped by the operator"}, [2]any{r.Success, r.MessageKey}, stop.name)
					size := logSize()
					entry, err := fingerprint.GetLogEntry(size - 1)
					require.NoError(t, err)
					assert.Equal(t, string(fingerprint.LogEntryAnnotation), entry.Type, stop.name)
					assert.Contains(t, entry.CanonicalJSON, `"note":"Audits of this model were stopped by the operator"`, stop.name)
					assert.Contains(t, entry.CanonicalJSON, `"target_log_index":`+strconv.FormatInt(before-1, 10), stop.name)
				}
				r = call(DeleteFingerprintAuditTarget, http.MethodDelete, ``, targetID)
				assert.Equal(t, [2]any{false, "Audit target {{id}} was not found"}, [2]any{r.Success, r.MessageKey})
				disabled := &model.FpAuditTarget{ModelKey: "synthetic-stop-model", AuditGroup: "default"}
				require.NoError(t, model.CreateFpAuditTarget(disabled))
				require.NoError(t, model.UpdateFpAuditTarget(disabled.Id, map[string]any{"enabled": false}))
				size := logSize()
				r = call(DeleteFingerprintAuditTarget, http.MethodDelete, ``, disabled.Id)
				assert.Equal(t, [2]any{true, "Deleted successfully"}, [2]any{r.Success, r.MessageKey}, "deleting a disabled target")
				assert.Equal(t, size, logSize())

				// The audit accounts: each change is an operation audit with
				// the account, its user and its group.
				previousRatios := ratio_setting.GroupRatio2JSONString()
				t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousRatios)) })
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"fp_reference":1}`))
				r = call(CreateFingerprintAuditAccount, http.MethodPost, `{"username":"fpaudit1","group":"default","token_name":"synthetic audit"}`, 0)
				require.True(t, r.Success, r.Message)
				first := r.Data["account"].(map[string]any)
				firstID := int64(first["id"].(float64))
				audit = lastAudit("fingerprint.audit_account.create")
				assert.Equal(t, fmt.Sprintf("Created fingerprint audit account %d (user %d, group default)", firstID, int64(first["user_id"].(float64))), audit.Content)
				assert.Equal(t, [3]string{strconv.FormatInt(firstID, 10), `"default"`, strconv.FormatInt(int64(first["token_id"].(float64)), 10)},
					[3]string{param(audit, "account_id"), param(audit, "group"), param(audit, "token_id")})
				r = call(RotateFingerprintAuditAccount, http.MethodPost, `{"username":"fpaudit2","token_name":"synthetic audit"}`, firstID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, true, r.Data["old_token_revoked"])
				second := r.Data["account"].(map[string]any)
				secondID := int64(second["id"].(float64))
				require.NotEqual(t, firstID, secondID)
				audit = lastAudit("fingerprint.audit_account.rotate")
				assert.Equal(t, fmt.Sprintf("Rotated the fingerprint audit account of group default to account %d (user %d)", secondID, int64(second["user_id"].(float64))), audit.Content)
				r = call(RetireFingerprintAuditAccount, http.MethodPost, `{}`, secondID)
				require.True(t, r.Success, r.MessageKey)
				audit = lastAudit("fingerprint.audit_account.retire")
				assert.Equal(t, fmt.Sprintf("Retired fingerprint audit account %d (user %d, group default)", secondID, int64(second["user_id"].(float64))), audit.Content)
				assert.Equal(t, strconv.FormatInt(secondID, 10), param(audit, "account_id"))
				r = call(RetireFingerprintAuditAccount, http.MethodPost, `{}`, secondID)
				assert.False(t, r.Success, "a retired account is not retired twice")
				assert.Equal(t, int64(1), countAudits("fingerprint.audit_account.retire"))

				// Checking an active account stores the outcome of the run
				// start check: a stop reason with its message when the run
				// could not start, the failure class of GET /v1/models, or
				// ok with the number of models listed.
				r = call(CreateFingerprintAuditAccount, http.MethodPost, `{"username":"fpaudit3","group":"default","token_name":"synthetic audit"}`, 0)
				require.True(t, r.Success, r.Message)
				third := r.Data["account"].(map[string]any)
				thirdID := int64(third["id"].(float64))
				checked := func(id int64, status string, problem any, models float64) {
					t.Helper()
					r := call(CheckFingerprintAuditAccount, http.MethodPost, `{}`, id)
					require.True(t, r.Success, r.MessageKey)
					assert.Equal(t, [3]any{status, problem, models}, [3]any{r.Data["status"], r.Data["problem"], r.Data["models_listed"]})
					assert.Equal(t, status, r.Data["account"].(map[string]any)["last_check_status"])
					stored, err := model.GetFpAuditAccount(id)
					require.NoError(t, err)
					assert.Equal(t, status, stored.LastCheckStatus)
				}
				checked(thirdID, fingerprint.AuditStopStopped,
					map[string]any{"key": "The public API base URL of end-to-end audits is not configured"}, 0)
				var models atomic.Int64 // the status GET /v1/models answers
				models.Store(http.StatusOK)
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path != "/v1/models" {
						http.NotFound(w, req)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(int(models.Load()))
					if models.Load() == http.StatusOK {
						_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m-1"},{"id":"m-2"}]}`))
						return
					}
					_, _ = w.Write([]byte(`{"error":{"message":"synthetic refusal","type":"invalid_request_error"}}`))
				}))
				t.Cleanup(gateway.Close)
				lab := fingerprintDeps(gateway.URL)
				lab.Now = deps.Now
				fingerprint.Configure(lab)
				checked(thirdID, "ok", nil, 2)
				models.Store(http.StatusUnauthorized)
				checked(thirdID, string(fingerprint.FailureUnauthorized), nil, 0)
				fingerprint.Configure(deps)
				require.NoError(t, db.Model(&model.User{}).Where("id = ?", int(third["user_id"].(float64))).Update("group", "vip").Error)
				checked(thirdID, fingerprint.AuditStopAccountTampered,
					map[string]any{"key": "Audit account {{id}} no longer matches its user and token ({{field}})",
						"params": map[string]any{"id": float64(thirdID), "field": "user.group"}}, 0)

				// Checking a retired account whose token is still live
				// revokes that token and writes no check status.
				firstAccount, err := model.GetFpAuditAccount(firstID)
				require.NoError(t, err)
				live := &model.Token{UserId: firstAccount.UserId, Name: "synthetic live", Key: "synthetic-live-token-key", Status: common.TokenStatusEnabled}
				require.NoError(t, db.Create(live).Error)
				require.NoError(t, db.Model(&model.FpAuditAccount{}).Where("id = ?", firstID).Update("token_id", live.Id).Error)
				firstAccount.TokenId = live.Id
				view, err := fingerprintAuditAccountView(firstAccount, true)
				require.NoError(t, err)
				assert.True(t, view.OldTokenLive)
				r = call(CheckFingerprintAuditAccount, http.MethodPost, `{}`, firstID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{model.FpAuditAccountStatusRetired, false, ""}, [3]any{r.Data["status"],
					r.Data["account"].(map[string]any)["old_token_live"], r.Data["account"].(map[string]any)["last_check_status"]})
				_, err = model.GetTokenById(live.Id)
				assert.ErrorIs(t, err, gorm.ErrRecordNotFound)

				// The overview: the log exists, and each missing piece is a
				// warning; a root that a webhook reaches clears its warning.
				overview := func() []any {
					t.Helper()
					// The overview is cached for 10 seconds; the console
					// reads it fresh after a change.
					fingerprint.InvalidateConsoleCaches()
					r := call(GetFingerprintAdminStatus, http.MethodGet, ``, 0)
					require.True(t, r.Success, r.MessageKey)
					assert.Equal(t, true, r.Data["log"].(map[string]any)["initialized"])
					return r.Data["warnings"].([]any)
				}
				// Names with no check on: only that warning about them, and no
				// warning about deep comparison while no name has it.
				warnings := overview()
				assert.Subset(t, warnings, []any{fingerprint.OverviewWarningNamesNotAudited, fingerprint.OverviewWarningRootNoticeUnreachable})
				for _, code := range []string{fingerprint.OverviewWarningMethodWithoutAudit, fingerprint.OverviewWarningFillersNotConfigured,
					fingerprint.OverviewWarningE2EBaseURLMissing} {
					assert.NotContains(t, warnings, code)
				}
				// A name in the quick checks and one waiting for deep comparison.
				quickName := &model.FpAuditTarget{ModelKey: "synthetic-overview-quick", QuickCheck: true}
				deepName := &model.FpAuditTarget{ModelKey: "synthetic-overview-deep", PendingEnable: true}
				for _, target := range []*model.FpAuditTarget{quickName, deepName} {
					require.NoError(t, model.CreateFpAuditTarget(target))
				}
				warnings = overview()
				assert.Subset(t, warnings, []any{fingerprint.OverviewWarningMethodWithoutAudit, fingerprint.OverviewWarningE2EBaseURLMissing,
					fingerprint.OverviewWarningFillersNotConfigured, fingerprint.OverviewWarningRootNoticeUnreachable,
					fingerprint.OverviewWarningQuickDailyOffMaster, fingerprint.OverviewWarningQuickAccountLow})
				assert.NotContains(t, warnings, fingerprint.OverviewWarningLogNotInitialized)
				fingerprint.InvalidateConsoleCaches()
				fingerprint.InvalidatePublicModelSummaries()
				overviewReply := call(GetFingerprintAdminStatus, http.MethodGet, ``, 0)
				require.True(t, overviewReply.Success, overviewReply.MessageKey)
				targetCounts, coverage := overviewReply.Data["targets"].(map[string]any), overviewReply.Data["quick_coverage"].(map[string]any)
				// A name only waiting for its baseline with quick checks off
				// (what the previous version's one-click setup saved) has no
				// check running yet: it counts as unaudited, so the hint and
				// its one-click "turn quick on" cover it.
				assert.Equal(t, [4]any{float64(1), float64(1), float64(3), float64(1)},
					[4]any{targetCounts["quick_on"], targetCounts["deep_waiting"], targetCounts["unaudited"], coverage["alias"]})
				assert.Contains(t, warnings, fingerprint.OverviewWarningNamesNotAudited)
				assert.Equal(t, map[string]any{"consistent": float64(0), "inconsistent": float64(0), "pending_review": float64(0),
					"insufficient": float64(1), "not_audited": float64(0), "relay": float64(0)}, overviewReply.Data["public_counts"],
					"the quick name cannot be verified; a name only waiting for deep comparison is not listed")
				t.Cleanup(func() {
					for _, target := range []*model.FpAuditTarget{quickName, deepName} {
						_ = model.DeleteFpAuditTarget(target.Id)
					}
				})
				// The base URL flag is the setting's; a lab origin is not a
				// base URL, but audits need none while it overrides it.
				e2e := func() map[string]any {
					t.Helper()
					r := call(GetFingerprintAdminStatus, http.MethodGet, ``, 0)
					require.True(t, r.Success, r.MessageKey)
					return r.Data["e2e"].(map[string]any)
				}
				assert.Equal(t, map[string]any{"base_url_configured": false, "policy": "", "lab_override_active": false}, e2e())
				fingerprint.Configure(lab)
				assert.Equal(t, map[string]any{"base_url_configured": false, "policy": string(fingerprint.OriginPolicyLab), "lab_override_active": true}, e2e())
				assert.NotContains(t, overview(), fingerprint.OverviewWarningE2EBaseURLMissing)
				fingerprint.Configure(deps)
				t.Cleanup(func() {
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "e2e_base_url": ""}))
				})
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "e2e_base_url": "https://api.example.com"}))
				assert.Equal(t, map[string]any{"base_url_configured": true, "policy": string(fingerprint.OriginPolicyPublic), "lab_override_active": false}, e2e())
				assert.NotContains(t, overview(), fingerprint.OverviewWarningE2EBaseURLMissing)
				root.SetSetting(dto.UserSetting{NotifyType: dto.NotifyTypeWebhook, WebhookUrl: "https://hooks.example.test/notify"})
				require.NoError(t, db.Model(root).Update("setting", root.Setting).Error)
				assert.NotContains(t, overview(), fingerprint.OverviewWarningRootNoticeUnreachable)

				// The evaluation bundle download, for a method version that
				// registers a criterion, a finished lab evaluation run of it
				// (one that sent nothing) and a checkpoint over the method
				// entry: the canonical bundle as an attachment named after
				// its SHA-256, which a header carries in full, never cached.
				def := fingerprint.CurrentMethodDefinition(nil)
				evalSuite := *def.Suite.Audit
				evalSuite.Evaluation = map[string]string{"honest": "result:REJECT"}
				def.Suite.Audit = &evalSuite
				version, err := fingerprint.ActivateMethod(def, deps.Now().Unix())
				require.NoError(t, err)
				evalRun := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "synthetic-eval-model", MethodVersion: version.Version,
					NetworkPolicy: model.FpNetworkPolicyLab, TriggerKind: model.FpTriggerEval, TriggerRef: "eval:honest",
					Status: model.FpRunStatusSucceeded, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(evalRun))
				// The scenario manifest the lab registered on the method entry.
				manifest := `{"planned_runs":55,"schema":"fp-eval-manifest/v1"}`
				manifestSum := sha256.Sum256([]byte(manifest))
				logged, err := model.GetFpMethodVersion(version.Version)
				require.NoError(t, err)
				_, err = fingerprint.AppendAnnotation(context.Background(), logged.LogIndex, "eval_manifest sha256:"+hex.EncodeToString(manifestSum[:]))
				require.NoError(t, err)
				_, err = fingerprint.SignCheckpoint(context.Background())
				require.NoError(t, err)
				spec := fingerprint.EvalBundleSpec{Model: "synthetic-eval-model", MethodVersion: version.Version, Manifest: manifest}
				recorder, _ = serve(GetFingerprintEvalBundle, http.MethodGet,
					"/api/fingerprints/admin/evals/bundle?model="+spec.Model+"&method_version="+spec.MethodVersion, ``, nil)
				assert.Contains(t, recorder.Body.String(), `"Invalid parameters"`, "a bundle needs its manifest")
				recorder, _ = serve(GetFingerprintEvalBundle, http.MethodGet,
					"/api/fingerprints/admin/evals/bundle?model="+spec.Model+"&method_version="+spec.MethodVersion+
						"&manifest="+base64.RawURLEncoding.EncodeToString([]byte(manifest)), ``, nil)
				body := recorder.Body.Bytes()
				sum := sha256.Sum256(body)
				digest := hex.EncodeToString(sum[:])
				assert.Equal(t, [4]string{"application/json", `attachment; filename="fp-eval-bundle-` + digest[:12] + `.json"`, digest, "private, no-store"},
					[4]string{recorder.Header().Get("Content-Type"), recorder.Header().Get("Content-Disposition"),
						recorder.Header().Get("X-Fingerprint-Bundle-Sha256"), recorder.Header().Get("Cache-Control")})
				bundle, err := fingerprint.BuildEvalBundle(context.Background(), spec)
				require.NoError(t, err)
				assert.Equal(t, string(bundle), string(body), "the download is the bundle, byte for byte")
				var fields map[string]any
				require.NoError(t, common.Unmarshal(body, &fields))
				assert.Equal(t, [5]any{fingerprint.EvalBundleSchemaV2, spec.Model, spec.MethodVersion, []any{float64(evalRun.Id)}, manifest},
					[5]any{fields["schema"], fields["model"], fields["method_version"], fields["unsent_run_ids"], fields["manifest"]})

				// A reference's upstream model without a whole profile: on
				// the default profile when created, on the stored one when
				// updated; never together with params_profile.
				const sharedKey = "synthetic-shared-model"
				referenceBody := `{"model_key":"` + sharedKey + `","source_type":"openrouter","vendor":"google","api_key":"sk-or-synthetic-0123456789",` +
					`"price_input_per_m":0.3,"price_output_per_m":2.5,"role":"reference"`
				r = call(CreateFingerprintReference, http.MethodPost, referenceBody+`,"upstream_model":"google/`+sharedKey+`","params_profile":{}}`, 0)
				assert.Equal(t, [2]any{false, "upstream_model cannot be sent together with params_profile"}, [2]any{r.Success, r.MessageKey})
				r = call(CreateFingerprintReference, http.MethodPost, referenceBody+`,"upstream_model":" google/`+sharedKey+` "}`, 0)
				require.True(t, r.Success, r.MessageKey)
				sharedRefID := int64(r.Data["id"].(float64))
				refProfile := r.Data["params_profile"].(map[string]any)
				assert.Equal(t, [2]any{"google/" + sharedKey, "low"}, [2]any{refProfile["upstream_model"], refProfile["audit"].(map[string]any)["reasoning_effort"]},
					"the Google default profile with the upstream model")
				r = call(UpdateFingerprintReference, http.MethodPut, `{"upstream_model":"bad model"}`, sharedRefID)
				assert.Equal(t, [2]any{false, "Model name {{model}} is invalid"}, [2]any{r.Success, r.MessageKey})
				r = call(UpdateFingerprintReference, http.MethodPut, `{"upstream_model":""}`, sharedRefID)
				require.True(t, r.Success, r.MessageKey)
				refProfile = r.Data["params_profile"].(map[string]any)
				assert.Equal(t, [2]any{nil, "low"}, [2]any{refProfile["upstream_model"], refProfile["audit"].(map[string]any)["reasoning_effort"]},
					"cleared on the stored profile")
				r = call(UpdateFingerprintReference, http.MethodPut, `{"upstream_model":"google/`+sharedKey+`"}`, sharedRefID)
				require.True(t, r.Success, r.MessageKey)

				// Site names audited against a shared baseline: the baseline
				// key's checks, its one spelling for the target's own key,
				// and the Gemini-path check at save.
				now := deps.Now().Unix()
				for key, protocol := range map[string]fingerprint.Protocol{sharedKey: fingerprint.ProtocolOpenAIChat, "synthetic-gemini-model": fingerprint.ProtocolGemini} {
					baseline := &model.FpBaseline{ModelKey: key, SourceType: fingerprint.SourceTypeOpenRouter, ReferenceId: sharedRefID,
						Status: model.FpBaselineStatusActive, CapturedAt: now, Data: model.LongText(`{"protocol":"` + string(protocol) + `"}`), LogIndex: model.FpLogIndexNone}
					require.NoError(t, model.CreateFpBaseline(model.DB, baseline))
				}
				const siteName = "[S]" + sharedKey
				for body, want := range map[string][2]any{
					`{"model_key":"` + siteName + `","baseline_model_key":"bad key","enabled":false}`:                                    {"Model name {{model}} is invalid", map[string]any{"model": "bad key"}},
					`{"model_key":"` + siteName + `","baseline_model_key":"synthetic-missing-model","enabled":true}`:                     {"Model {{model}} has no baseline that can be audited", map[string]any{"model": "synthetic-missing-model"}},
					`{"model_key":"` + siteName + `","baseline_model_key":"synthetic-gemini-model","enabled":true}`:                      {"Model name {{model}} cannot be audited on the Gemini protocol", map[string]any{"model": siteName}},
					`{"model_key":"` + siteName + `","baseline_model_key":"` + sharedKey + `","audit_protocol":"gemini","enabled":true}`: {"Model name {{model}} cannot be audited on the Gemini protocol", map[string]any{"model": siteName}},
					`{"model_key":"` + siteName + `","relay":"yes"}`:                                                                     {"Invalid request parameters: {{error}}", nil},
				} {
					r := call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					if want[1] == nil {
						assert.Equal(t, [2]any{false, want[0]}, [2]any{r.Success, r.MessageKey}, body)
						continue
					}
					assert.Equal(t, [3]any{false, want[0], want[1]}, [3]any{r.Success, r.MessageKey, r.MessageParams}, body)
				}
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"synthetic-plain-name","baseline_model_key":"synthetic-gemini-model","enabled":true}`, 0)
				require.True(t, r.Success, "a name of URL path characters goes on the Gemini path: %s", r.MessageKey)
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"synthetic-own-model","baseline_model_key":" synthetic-own-model ","enabled":false}`, 0)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"", false}, [2]any{r.Data["baseline_model_key"], r.Data["relay"]}, "its own key is stored empty")
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"`+siteName+`","baseline_model_key":"`+sharedKey+`","audit_group":"default","enabled":true,"quick_check":false}`, 0)
				require.True(t, r.Success, r.MessageKey)
				sharedID := int64(r.Data["id"].(float64))
				assert.Equal(t, [3]any{siteName, sharedKey, false}, [3]any{r.Data["public_name"], r.Data["baseline_model_key"], r.Data["relay"]})

				// The relay flag: shown at once in this node's summaries,
				// and kept by a PUT that leaves it out.
				summaryOf := func() fingerprint.PublicModelSummary {
					t.Helper()
					list, err := fingerprint.PublicModelSummaries(now)
					require.NoError(t, err)
					i := slices.IndexFunc(list.Items, func(item fingerprint.PublicModelSummary) bool { return item.Name == siteName })
					require.GreaterOrEqual(t, i, 0)
					return list.Items[i]
				}
				t.Cleanup(fingerprint.InvalidatePublicModelSummaries)
				assert.Equal(t, [2]any{false, fingerprint.PublicStateNotAudited}, [2]any{summaryOf().Relay, summaryOf().State})
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"relay":true}`, sharedID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{true, fingerprint.PublicStateRelay}, [2]any{summaryOf().Relay, summaryOf().State}, "not the cached build")
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"audits_per_day":2}`, sharedID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{true, sharedKey, float64(2)}, [3]any{r.Data["relay"], r.Data["baseline_model_key"], r.Data["audits_per_day"]})

				// The suggestion answer for a site name served by a channel
				// that maps it to the real model (its content is
				// TestSuggestTarget's).
				const legacyName = "[L]" + sharedKey
				mapping := `{"` + legacyName + `":"` + sharedKey + `"}`
				require.NoError(t, db.Create(&model.Channel{Id: 90, Name: "synthetic-mapped-channel", Type: 1, Key: "synthetic-key", Group: "default",
					Models: legacyName, Status: common.ChannelStatusEnabled, ModelMapping: &mapping}).Error)
				require.NoError(t, db.Create(&model.Ability{Group: "default", Model: legacyName, ChannelId: 90, Enabled: true}).Error)
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"`+sharedKey+`","public_name":"`+legacyName+`","audit_group":"default","enabled":true}`, 0)
				require.True(t, r.Success, r.MessageKey)
				legacyID := int64(r.Data["id"].(float64))
				_, r = serve(GetFingerprintTargetSuggestion, http.MethodGet, "/api/fingerprints/admin/target-suggestions?name="+url.QueryEscape(legacyName), ``, nil)
				require.True(t, r.Success, r.MessageKey)
				suggestions := r.Data["suggestions"].([]any)
				require.NotEmpty(t, suggestions)
				assert.Equal(t, [2]any{true, sharedKey}, [2]any{r.Data["existing_target"].(map[string]any)["legacy"], suggestions[0].(map[string]any)["baseline_model_key"]})
				for _, query := range []string{"", "?name=bad%01name", "?name=x&audit_group=" + strings.Repeat("g", 65)} {
					_, r = serve(GetFingerprintTargetSuggestion, http.MethodGet, "/api/fingerprints/admin/target-suggestions"+query, ``, nil)
					assert.Equal(t, [2]any{false, "Invalid parameters"}, [2]any{r.Success, r.MessageKey}, query)
				}

				// Converting the legacy target to per-name keying waits for
				// its active runs, and stops the audits of its old key: the
				// old key's public state is annotated as for a disabled
				// target.
				legacyStatus := &model.FpModelStatus{ModelKey: sharedKey, Path: model.FpPathE2E, State: "ok"}
				require.NoError(t, db.Create(legacyStatus).Error)
				legacyStateIndex := logSize() - 1
				require.NoError(t, db.Model(legacyStatus).Update("state_log_index", legacyStateIndex).Error)
				pending := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: sharedKey, AuditTargetId: legacyID,
					Status: model.FpRunStatusPending, TriggerKind: model.FpTriggerManual, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(pending))
				convert := `{"model_key":"` + legacyName + `","baseline_model_key":"` + sharedKey + `"}`
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, convert, legacyID)
				assert.Equal(t, [3]any{false, "Audit target {{id}} has active runs", map[string]any{"id": float64(legacyID)}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
				assert.Equal(t, legacyStateIndex+1, logSize(), "a refused conversion annotates nothing")
				cancelled, err := model.CancelFpRun(pending.Id, fingerprint.AuditStopCancelled)
				require.NoError(t, err)
				require.True(t, cancelled)
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, convert, legacyID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [4]any{"Audits of this model were stopped by the operator", legacyName, legacyName, sharedKey},
					[4]any{r.MessageKey, r.Data["model_key"], r.Data["public_name"], r.Data["baseline_model_key"]})
				annotation, err := fingerprint.GetLogEntry(logSize() - 1)
				require.NoError(t, err)
				assert.Equal(t, string(fingerprint.LogEntryAnnotation), annotation.Type)
				assert.Contains(t, annotation.CanonicalJSON, `"target_log_index":`+strconv.FormatInt(legacyStateIndex, 10))

				// The run detail: an audit's record and the channel runs it
				// queued; a channel run's channel; never a registration's
				// layer results. The list filters by model.
				record := `{"version":"audit-record-v1","protocol":"openai_chat","decision":{"result":"REJECT","reason":"p_audit_below_alpha"},` +
					`"skipped":{"lineup":"no_lineup_pool"},"l3":{}}`
				audited := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: siteName, AuditTargetId: sharedID,
					Status: model.FpRunStatusSucceeded, Result: "REJECT", LayerResults: model.LongText(record), LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(audited))
				channelRun := &model.FpRun{Kind: model.FpRunKindChannel, Path: model.FpPathChannel, ModelKey: siteName, AuditTargetId: sharedID, ChannelId: 90,
					Status: model.FpRunStatusSucceeded, Result: "PASS", TriggerKind: model.FpTriggerReject, TriggerRef: "fp_runs:" + strconv.FormatInt(audited.Id, 10),
					LayerResults: model.LongText(record), LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(channelRun))
				registration := &model.FpRun{Kind: model.FpRunKindBaseline, ModelKey: sharedKey, Status: model.FpRunStatusFailed,
					LayerResults: `{"sealed":"synthetic sealed working state"}`, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(registration))
				r = call(GetFingerprintRun, http.MethodGet, ``, audited.Id)
				require.True(t, r.Success, r.MessageKey)
				auditRecord := r.Data["audit"].(map[string]any)
				assert.Equal(t, [2]any{"audit-record-v1", map[string]any{"lineup": "no_lineup_pool"}}, [2]any{auditRecord["version"], auditRecord["skipped"]})
				channelRuns := r.Data["channel_runs"].([]any)
				require.Len(t, channelRuns, 1)
				assert.Equal(t, float64(channelRun.Id), channelRuns[0].(map[string]any)["run_id"])
				assert.NotContains(t, r.Data, "channel_id")
				r = call(GetFingerprintRun, http.MethodGet, ``, channelRun.Id)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{float64(90), "synthetic-mapped-channel", true}, [3]any{r.Data["channel_id"], r.Data["channel_name"], r.Data["audit"] != nil})
				recorder, r = serve(GetFingerprintRun, http.MethodGet, "/api/fingerprints/admin", ``, gin.Params{{Key: "id", Value: strconv.FormatInt(registration.Id, 10)}})
				require.True(t, r.Success, r.MessageKey)
				assert.NotContains(t, r.Data, "audit")
				assert.NotContains(t, recorder.Body.String(), "synthetic sealed working state")
				_, r = serve(ListFingerprintRuns, http.MethodGet, "/api/fingerprints/admin/runs?model_key="+url.QueryEscape(siteName), ``, nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, float64(2), r.Data["total"], "the query reaches the model filter")
				for _, item := range r.Data["items"].([]any) {
					assert.NotContains(t, item, "audit", "the list carries no record")
				}
				_, r = serve(ListFingerprintRuns, http.MethodGet, "/api/fingerprints/admin/runs?model_key="+strings.Repeat("m", 129), ``, nil)
				assert.Equal(t, [2]any{false, "Invalid parameters"}, [2]any{r.Success, r.MessageKey})

				// The simpler setup (spec §10.1): vendor keys, the delete
				// refusals, bulk add and enable-ready, quick checks, one-click
				// setup with its registration queue, and the site price.
				type listReply struct {
					Success    bool    `json:"success"`
					MessageKey string  `json:"message_key"`
					Data       []any   `json:"data"`
					DataKeyOK  *bool   `json:"data_key_ok"`
					Node       *string `json:"node"`
				}
				list := func(handler gin.HandlerFunc, target string) listReply {
					t.Helper()
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodGet, target, nil)
					c.Set("id", root.Id)
					c.Set("role", common.RoleRootUser)
					handler(c)
					var r listReply
					require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &r), recorder.Body.String())
					require.True(t, r.Success, recorder.Body.String())
					return r
				}
				vendorCall := func(handler gin.HandlerFunc, method, source, body string) (*httptest.ResponseRecorder, reply) {
					t.Helper()
					return serve(handler, method, "/api/fingerprints/admin/vendor-keys/"+source, body, gin.Params{{Key: "source", Value: source}})
				}
				idOf := func(r reply) int64 {
					t.Helper()
					require.True(t, r.Success, r.MessageKey)
					return int64(r.Data["id"].(float64))
				}
				findItem := func(items []any, field string, value any) map[string]any {
					t.Helper()
					for _, item := range items {
						if m := item.(map[string]any); m[field] == value {
							return m
						}
					}
					require.Failf(t, "item not found", "%s = %v", field, value)
					return nil
				}

				// Vendor keys: a reference without a key of its own is refused
				// until the vendor key of its source exists, then saved with
				// key_source vendor. The key is never answered; the operation
				// audits name the source only.
				const vendorSecret = "sk-or-v1-synthetic-vendor-0123456789abcdef"
				waitRefBody := `{"model_key":"synthetic-wait-model","source_type":"openrouter","vendor":"google",` +
					`"price_input_per_m":0.3,"price_output_per_m":2.5,"role":"reference"}`
				r = call(CreateFingerprintReference, http.MethodPost, waitRefBody, 0)
				assert.Equal(t, [3]any{false, "No API key for {{source}}: add one under Vendor keys", map[string]any{"source": "openrouter"}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
				_, r = vendorCall(SetFingerprintVendorKey, http.MethodPut, "mistral", `{"api_key":"`+vendorSecret+`"}`)
				assert.Equal(t, [2]any{false, "Unknown key source {{source}}"}, [2]any{r.Success, r.MessageKey})
				recorder, r = vendorCall(SetFingerprintVendorKey, http.MethodPut, "openrouter", `{"api_key":"`+vendorSecret+`"}`)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [4]any{"Vendor key saved", true, "…cdef", true}, [4]any{r.MessageKey, r.Data["configured"], r.Data["key_hint"], r.Data["readable"]})
				assert.NotContains(t, recorder.Body.String(), vendorSecret)
				vendorAudit := lastAudit("fingerprint.vendor_key.set")
				vendorParams, err := common.Marshal(vendorAudit.Other.Op.Params)
				require.NoError(t, err)
				assert.JSONEq(t, `{"source":"openrouter"}`, string(vendorParams))
				assert.Equal(t, "Set the fingerprint vendor key of openrouter", vendorAudit.Content)
				keys := list(ListFingerprintVendorKeys, "/api/fingerprints/admin/vendor-keys")
				require.Len(t, keys.Data, 4)
				require.NotNil(t, keys.DataKeyOK)
				require.NotNil(t, keys.Node)
				assert.Equal(t, [3]any{true, "openrouter", "anthropic"}, [3]any{*keys.DataKeyOK, keys.Data[0].(map[string]any)["source"], keys.Data[2].(map[string]any)["source"]})
				r = call(CreateFingerprintReference, http.MethodPost, waitRefBody, 0)
				waitRefID := idOf(r)
				assert.Equal(t, [2]any{"vendor", false}, [2]any{r.Data["key_source"], r.Data["has_api_key"]})
				refs := list(ListFingerprintReferences, "/api/fingerprints/admin/references")
				assert.Equal(t, "own", findItem(refs.Data, "id", float64(sharedRefID))["key_source"])
				_, r = vendorCall(SetFingerprintVendorKey, http.MethodPut, "google", `{"api_key":"`+vendorSecret+`"}`)
				require.True(t, r.Success, r.MessageKey)
				_, r = vendorCall(DeleteFingerprintVendorKey, http.MethodDelete, "google", ``)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{"Vendor key deleted", "google", float64(0)}, [3]any{r.MessageKey, r.Data["source"], r.Data["references_using"]})
				vendorAudit = lastAudit("fingerprint.vendor_key.delete")
				vendorParams, err = common.Marshal(vendorAudit.Other.Op.Params)
				require.NoError(t, err)
				assert.JSONEq(t, `{"source":"google"}`, string(vendorParams))
				var vendorAudits []model.AuditLog
				require.NoError(t, model.LOG_DB.Where("action LIKE ?", "fingerprint.vendor_key.%").Find(&vendorAudits).Error)
				require.Len(t, vendorAudits, 3)
				stored, err = common.Marshal(vendorAudits)
				require.NoError(t, err)
				assert.NotContains(t, string(stored), vendorSecret)

				// A reference is not deleted while a run uses it or a baseline
				// is built from it; a target not while one of its runs has not
				// finished. The refusals name the blocking row.
				waitRun := &model.FpRun{Kind: model.FpRunKindBaseline, ModelKey: "synthetic-wait-model", ReferenceId: waitRefID,
					Status: model.FpRunStatusPending, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(waitRun))
				r = call(DeleteFingerprintReference, http.MethodDelete, ``, waitRefID)
				assert.Equal(t, [3]any{false, "Reference {{id}} cannot be deleted: run #{{run}} has not finished",
					map[string]any{"id": float64(waitRefID), "run": float64(waitRun.Id)}}, [3]any{r.Success, r.MessageKey, r.MessageParams})
				cancelled, err = model.CancelFpRun(waitRun.Id, fingerprint.AuditStopCancelled)
				require.NoError(t, err)
				require.True(t, cancelled)
				var sharedBaselines []int64
				require.NoError(t, db.Model(&model.FpBaseline{}).Where("reference_id = ?", sharedRefID).Order("id DESC").Limit(1).Pluck("id", &sharedBaselines).Error)
				require.Len(t, sharedBaselines, 1)
				r = call(DeleteFingerprintReference, http.MethodDelete, ``, sharedRefID)
				assert.Equal(t, [3]any{false, "Reference {{id}} cannot be deleted: baseline #{{baseline}} is built from it",
					map[string]any{"id": float64(sharedRefID), "baseline": float64(sharedBaselines[0])}}, [3]any{r.Success, r.MessageKey, r.MessageParams})
				busyRun := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: siteName, AuditTargetId: sharedID,
					Status: model.FpRunStatusPending, TriggerKind: model.FpTriggerManual, LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpRun(busyRun))
				r = call(DeleteFingerprintAuditTarget, http.MethodDelete, ``, sharedID)
				assert.Equal(t, [3]any{false, "Site name {{name}} cannot be deleted: run #{{run}} has not finished",
					map[string]any{"id": float64(sharedID), "name": siteName, "run": float64(busyRun.Id)}}, [3]any{r.Success, r.MessageKey, r.MessageParams})
				cancelled, err = model.CancelFpRun(busyRun.Id, fingerprint.AuditStopCancelled)
				require.NoError(t, err)
				require.True(t, cancelled)

				// logged_state: only a target whose model key has a public
				// state in the log (deleting it annotates that state).
				siteStatus := &model.FpModelStatus{ModelKey: siteName, Path: model.FpPathE2E, State: "ok"}
				require.NoError(t, db.Create(siteStatus).Error)
				require.NoError(t, db.Model(siteStatus).Update("state_log_index", logSize()-1).Error)
				views := list(ListFingerprintAuditTargets, "/api/fingerprints/admin/audit-targets?fresh=1")
				assert.Equal(t, [2]any{true, false}, [2]any{findItem(views.Data, "id", float64(sharedID))["logged_state"],
					findItem(views.Data, "id", float64(legacyID))["logged_state"]})

				// Bulk add: a name with a reference of its real model is
				// enabled, one whose real model has no baseline waits
				// (disabled, pending), a malformed or existing name is
				// skipped; audits start only while the feature is on.
				const flashName = "[按次]gemini-3.8-flash"
				require.NoError(t, db.Create(&model.Channel{Id: 91, Name: "synthetic-flash-channel", Type: 1, Key: "synthetic-key", Group: "default",
					Models: flashName + ",[B]" + sharedKey + ",[C]" + sharedKey + ",synthetic-token-model", Status: common.ChannelStatusEnabled}).Error)
				for _, name := range []string{flashName, "[B]" + sharedKey, "[C]" + sharedKey, "synthetic-token-model"} {
					require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: 91, Enabled: true}).Error)
				}
				// Without deep comparison (the default): quick checks only, on
				// when the member is absent, no readiness check, and a relay
				// name keeps the global audit frequency.
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["[Q1]`+sharedKey+`","[Q2]`+sharedKey+`"],"audit_group":"default","relay":true}`, nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"Added {{created}} site names", map[string]any{"created": float64(2)}}, [2]any{r.MessageKey, r.MessageParams})
				assert.Equal(t, [4]any{float64(0), float64(0), float64(0), float64(2)},
					[4]any{r.Data["enabled_count"], r.Data["pending_count"], r.Data["audits_start"], r.Data["quick_count"]})
				var quickIDs []int64
				for _, item := range r.Data["created"].([]any) {
					created, err := model.GetFpAuditTarget(int64(item.(map[string]any)["id"].(float64)))
					require.NoError(t, err)
					assert.Equal(t, [6]any{false, false, true, true, 0, sharedKey},
						[6]any{created.Enabled, created.PendingEnable, created.QuickCheck, created.Relay, created.AuditsPerDay, created.BaselineKey()}, created.PublicName)
					quickIDs = append(quickIDs, created.Id)
				}
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["[Q3]`+sharedKey+`"],"audit_group":"default","quick_check":false}`, nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, float64(0), r.Data["quick_count"], "an explicit false is kept")
				q3ID := int64(r.Data["created"].([]any)[0].(map[string]any)["id"].(float64))

				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["[B]`+sharedKey+`"," `+flashName+` ","bad\u0001name","`+siteName+`"],"audit_group":"default","quick_check":true,"relay":true,"deep":true}`, nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"Added {{created}} site names, {{pending}} wait for their baseline", map[string]any{"created": float64(2), "pending": float64(1)}},
					[2]any{r.MessageKey, r.MessageParams})
				assert.Equal(t, [3]any{float64(1), float64(1), float64(0)}, [3]any{r.Data["enabled_count"], r.Data["pending_count"], r.Data["audits_start"]},
					"no audit starts while the feature is off")
				bulkCreated := r.Data["created"].([]any)
				require.Len(t, bulkCreated, 2)
				enabledItem, pendingItem := findItem(bulkCreated, "public_name", "[B]"+sharedKey), findItem(bulkCreated, "public_name", flashName)
				assert.Equal(t, [4]any{true, false, sharedKey, nil}, [4]any{enabledItem["enabled"], enabledItem["pending_enable"], enabledItem["baseline_model_key"], enabledItem["not_ready"]})
				assert.Equal(t, [4]any{false, true, "gemini-3.8-flash", "Model {{model}} has no baseline that can be audited"},
					[4]any{pendingItem["enabled"], pendingItem["pending_enable"], pendingItem["baseline_model_key"], pendingItem["not_ready"].(map[string]any)["key"]})
				for _, item := range []map[string]any{enabledItem, pendingItem} {
					created, err := model.GetFpAuditTarget(int64(item["id"].(float64)))
					require.NoError(t, err)
					assert.Equal(t, [2]any{true, 1}, [2]any{created.Relay, created.AuditsPerDay}, "a relay name starts at one audit a day")
				}
				flashID := int64(pendingItem["id"].(float64))
				assert.ElementsMatch(t, []any{
					map[string]any{"name": "bad\u0001name", "reason": fingerprint.BulkSkipNameInvalid},
					map[string]any{"name": siteName, "reason": fingerprint.BulkSkipExists},
				}, r.Data["skipped"])
				setFeature(true)
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["[C]`+sharedKey+`"],"audit_group":"default","deep":true}`, nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{float64(1), float64(1)}, [2]any{r.Data["enabled_count"], r.Data["audits_start"]})
				plain, err := model.GetFpAuditTarget(int64(r.Data["created"].([]any)[0].(map[string]any)["id"].(float64)))
				require.NoError(t, err)
				assert.Equal(t, [2]any{false, 0}, [2]any{plain.Relay, plain.AuditsPerDay}, "other names follow the global frequency")
				setFeature(false)
				// A name another request adds between this request's read and
				// its insert is reported as existing, not as an error.
				const raceName = "[R]" + sharedKey
				var raced atomic.Bool
				raced.Store(true)
				require.NoError(t, db.Callback().Query().After("gorm:query").Register("fp_test:concurrent_bulk_add", func(tx *gorm.DB) {
					if tx.Statement.Table == "fp_audit_targets" && raced.CompareAndSwap(true, false) {
						other := &model.FpAuditTarget{ModelKey: raceName, PublicName: raceName, AuditGroup: "default"}
						require.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Create(other).Error)
					}
				}))
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["`+raceName+`"],"audit_group":"default"}`, nil)
				require.NoError(t, db.Callback().Query().Remove("fp_test:concurrent_bulk_add"))
				require.False(t, raced.Load(), "the concurrent insert ran")
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{[]any{}, []any{map[string]any{"name": raceName, "reason": fingerprint.BulkSkipExists}}},
					[2]any{r.Data["created"], r.Data["skipped"]})
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk", `{"names":[],"audit_group":"default"}`, nil)
				assert.Equal(t, [2]any{false, "Field {{field}} must be between {{min}} and {{max}}"}, [2]any{r.Success, r.MessageKey})

				// Bulk update: the regular quick checks and deep comparison of
				// many names at once.
				bulkUpdate := func(body string) reply {
					t.Helper()
					_, r := serve(BulkUpdateFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk-update", body, nil)
					return r
				}
				ids := func(list ...int64) string {
					parts := make([]string, len(list))
					for i, id := range list {
						parts[i] = strconv.FormatInt(id, 10)
					}
					return "[" + strings.Join(parts, ",") + "]"
				}
				many := make([]int64, 1001)
				for i := range many {
					many[i] = int64(i + 1)
				}
				for body, want := range map[string][2]any{
					`{"ids":[],"quick_check":true}`:                                    {"Field {{field}} must be between {{min}} and {{max}}", map[string]any{"field": "ids", "min": float64(1), "max": float64(1000)}},
					`{"ids":` + ids(many...) + `,"quick_check":true}`:                  {"Field {{field}} must be between {{min}} and {{max}}", map[string]any{"field": "ids", "min": float64(1), "max": float64(1000)}},
					`{"ids":` + ids(many[:201]...) + `,"deep":false}`:                  {"Field {{field}} must be between {{min}} and {{max}}", map[string]any{"field": "ids", "min": float64(1), "max": float64(200)}},
					`{"ids":` + ids(quickIDs[0]) + `}`:                                 {"Nothing to update: send quick_check or deep", nil},
					`{"ids":` + ids(quickIDs[0]) + `,"quick_check":true,"relay":true}`: {"relay can only be sent together with deep set to true", nil},
					`{"ids":` + ids(quickIDs[0], quickIDs[0]) + `,"quick_check":true}`: {"Duplicate audit target {{id}}", map[string]any{"id": float64(quickIDs[0])}},
					`{"ids":[987654],"quick_check":true}`:                              {"Audit target {{id}} was not found", map[string]any{"id": float64(987654)}},
				} {
					r := bulkUpdate(body)
					if want[1] == nil {
						assert.Equal(t, [2]any{false, want[0]}, [2]any{r.Success, r.MessageKey}, body)
						continue
					}
					assert.Equal(t, [3]any{false, want[0], want[1]}, [3]any{r.Success, r.MessageKey, r.MessageParams}, body)
				}
				r = bulkUpdate(`{"ids":` + ids(quickIDs[0], quickIDs[1], q3ID) + `,"quick_check":true,"unknown":1}`)
				assert.Equal(t, [2]any{false, "Invalid request parameters: {{error}}"}, [2]any{r.Success, r.MessageKey})
				r = bulkUpdate(`{"ids":` + ids(quickIDs[0], quickIDs[1], q3ID) + `,"quick_check":true}`)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{"Updated {{n}} site names", map[string]any{"n": float64(1)}, float64(1)}, [3]any{r.MessageKey, r.MessageParams, r.Data["updated"]},
					"only [Q3] changed")
				// Deep comparison on: a ready name is switched on (relay with
				// one audit a day), one without a baseline waits, any other
				// failure is listed.
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"[G]`+sharedKey+`","baseline_model_key":"synthetic-gemini-model"}`, 0)
				require.True(t, r.Success, r.MessageKey)
				geminiID := idOf(r)
				r = bulkUpdate(`{"ids":` + ids(quickIDs[0], flashID, geminiID) + `,"deep":true,"relay":true}`)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [4]any{[]any{float64(quickIDs[0])}, []any{float64(flashID)}, float64(2), float64(geminiID)},
					[4]any{r.Data["deep_enabled"], r.Data["deep_waiting"], r.Data["updated"], r.Data["failed"].([]any)[0].(map[string]any)["id"]})
				assert.Equal(t, "Model name {{model}} cannot be audited on the Gemini protocol",
					r.Data["failed"].([]any)[0].(map[string]any)["error"].(map[string]any)["key"])
				switched, err := model.GetFpAuditTarget(quickIDs[0])
				require.NoError(t, err)
				assert.Equal(t, [4]any{true, false, true, 1}, [4]any{switched.Enabled, switched.PendingEnable, switched.Relay, switched.AuditsPerDay})
				// Deep comparison off: the logged state of a formerly deep-on
				// name gets its permanent "audits stopped" note.
				logBefore := logSize()
				require.NoError(t, db.Create(&model.FpModelStatus{ModelKey: "[Q1]" + sharedKey, Path: model.FpPathE2E, State: "ok", StateLogIndex: logBefore - 1}).Error)
				r = bulkUpdate(`{"ids":` + ids(quickIDs[0], quickIDs[1]) + `,"deep":false}`)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [4]any{[]any{float64(quickIDs[0])}, float64(1), []any{}, float64(1)},
					[4]any{r.Data["deep_stopped"], r.Data["annotated"], r.Data["annotation_failed"], r.Data["updated"]})
				assert.Equal(t, logBefore+1, logSize())
				stopped, err := model.GetFpAuditTarget(quickIDs[0])
				require.NoError(t, err)
				assert.Equal(t, [3]any{false, false, true}, [3]any{stopped.Enabled, stopped.PendingEnable, stopped.QuickCheck})
				// The console row: vendor, quick checks, the public state as users
				// see it, the deep status.
				targetViews := list(ListFingerprintAuditTargets, "/api/fingerprints/admin/audit-targets?fresh=1")
				row := findItem(targetViews.Data, "id", float64(quickIDs[0]))
				quickView, publicView := row["quick"].(map[string]any), row["public"].(map[string]any)
				assert.Equal(t, [6]any{"other", true, false, true, fingerprint.QuickReasonAlias, "ok"},
					[6]any{row["vendor"], quickView["alias"], quickView["supported"], publicView["listed"], publicView["reason"],
						row["deep_status"].(map[string]any)["state"]})
				assert.NotContains(t, row, "latest_quick_check")

				// A relay name added without deep comparison starts at one audit
				// a day when deep comparison is turned on later, by the bulk
				// action (no relay member) or the per-name switch.
				r = bulkUpdate(`{"ids":` + ids(quickIDs[1]) + `,"deep":true}`)
				require.True(t, r.Success, r.MessageKey)
				relayLater, err := model.GetFpAuditTarget(quickIDs[1])
				require.NoError(t, err)
				assert.Equal(t, [3]any{true, true, 1}, [3]any{relayLater.Enabled, relayLater.Relay, relayLater.AuditsPerDay})
				_, r = serve(BulkAddFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/bulk",
					`{"names":["[Q4]`+sharedKey+`"],"audit_group":"default","relay":true}`, nil)
				require.True(t, r.Success, r.MessageKey)
				q4ID := int64(r.Data["created"].([]any)[0].(map[string]any)["id"].(float64))
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":true,"enable_when_ready":true}`, q4ID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{true, true, float64(1)}, [3]any{r.Data["enabled"], r.Data["relay"], r.Data["audits_per_day"]})
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":false}`, q4ID)
				require.True(t, r.Success, r.MessageKey)
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":true,"audits_per_day":0}`, q4ID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, float64(0), r.Data["audits_per_day"], "an explicit frequency is kept")
				require.True(t, bulkUpdate(`{"ids":`+ids(quickIDs[1], q4ID)+`,"deep":false}`).Success)
				require.NoError(t, model.DeleteFpAuditTarget(q4ID))

				// Saved before its baseline: enable_when_ready saves the target
				// disabled and pending; enable-ready enables those whose checks
				// pass and lists the others; an enable or an explicit disable
				// ends the wait.
				waitIDs := make([]int64, 2)
				for i := range waitIDs {
					body := fmt.Sprintf(`{"model_key":"[W%d]synthetic-wait-model","baseline_model_key":"synthetic-wait-model","audit_group":"default","enabled":true,"enable_when_ready":true}`, i)
					r = call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					waitIDs[i] = idOf(r)
					assert.Equal(t, [3]any{"Saved. Audits start after the baseline is ready", false, true}, [3]any{r.MessageKey, r.Data["enabled"], r.Data["pending_enable"]})
				}
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"[W9]synthetic-wait-model","baseline_model_key":"bad key","enabled":true,"enable_when_ready":true}`, 0)
				assert.Equal(t, [2]any{false, "Model name {{model}} is invalid"}, [2]any{r.Success, r.MessageKey}, "only a missing baseline waits")
				waitBaseline := &model.FpBaseline{ModelKey: "synthetic-wait-model", SourceType: fingerprint.SourceTypeOpenRouter, ReferenceId: waitRefID,
					Status: model.FpBaselineStatusActive, CapturedAt: now, Data: model.LongText(`{"protocol":"openai_chat"}`), LogIndex: model.FpLogIndexNone}
				require.NoError(t, model.CreateFpBaseline(model.DB, waitBaseline))
				r = call(DeleteFingerprintReference, http.MethodDelete, ``, waitRefID)
				assert.Equal(t, [3]any{false, "Reference {{id}} cannot be deleted: baseline #{{baseline}} is built from it",
					map[string]any{"id": float64(waitRefID), "baseline": float64(waitBaseline.Id)}}, [3]any{r.Success, r.MessageKey, r.MessageParams})
				_, r = serve(EnableReadyFingerprintAuditTargets, http.MethodPost, "/api/fingerprints/admin/audit-targets/enable-ready",
					fmt.Sprintf(`{"ids":[%d,%d]}`, waitIDs[0], flashID), nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"Enabled {{count}} site names", []any{float64(waitIDs[0])}}, [2]any{r.MessageKey, r.Data["enabled"]})
				failed := r.Data["failed"].([]any)
				require.Len(t, failed, 1)
				assert.Equal(t, [3]any{float64(flashID), flashName, "Model {{model}} has no baseline that can be audited"},
					[3]any{failed[0].(map[string]any)["id"], failed[0].(map[string]any)["public_name"], failed[0].(map[string]any)["error"].(map[string]any)["key"]})
				for _, want := range []struct {
					id             int64
					enabled, waits bool
				}{{waitIDs[0], true, false}, {waitIDs[1], false, true}, {flashID, false, true}} {
					target, err := model.GetFpAuditTarget(want.id)
					require.NoError(t, err)
					assert.Equal(t, [2]bool{want.enabled, want.waits}, [2]bool{target.Enabled, target.PendingEnable}, want.id)
				}
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":true}`, waitIDs[1])
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{true, false}, [2]any{r.Data["enabled"], r.Data["pending_enable"]}, "an enable ends the wait")
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"relay":true}`, flashID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{false, true}, [2]any{r.Data["enabled"], r.Data["pending_enable"]}, "another change keeps the wait")
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"enabled":false}`, flashID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{false, false}, [2]any{r.Data["enabled"], r.Data["pending_enable"]}, "an explicit disable ends the wait")

				// The site price of a quick-check estimate: per call or per
				// token from the public price list and the ratio of the audit
				// user's group using the token group (a special user-group
				// ratio first; with auto, the highest ratio it may be routed
				// to); unknown for a name the list lacks.
				previousUsable := setting.UserUsableGroups2JSONString()
				previousAuto := setting.AutoGroups2JsonString()
				previousGroupGroup := ratio_setting.GroupGroupRatio2JSONString()
				t.Cleanup(func() {
					require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsable))
					require.NoError(t, setting.UpdateAutoGroupsByJsonString(previousAuto))
					require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(previousGroupGroup))
					model.InvalidatePricingCache()
				})
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP"}`))
				require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["default","vip"]`))
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":2.5,"fp_reference":1}`))
				require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"`+flashName+`":0.05}`))
				require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"synthetic-token-model":1.5}`))
				require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"synthetic-token-model":4}`))
				model.InvalidatePricingCache()
				auditAccount, err := model.GetActiveFpAuditAccount("default")
				require.NoError(t, err)
				require.NotNil(t, auditAccount)
				setTokenGroup := func(group string) {
					t.Helper()
					require.NoError(t, db.Model(&model.FpAuditAccount{}).Where("id = ?", auditAccount.Id).Update("token_group", group).Error)
				}
				t.Cleanup(func() { setTokenGroup(auditAccount.TokenGroup) })
				setTokenGroup("default")
				for _, tc := range []struct {
					name, tokenGroup string
					want             fingerprint.SitePrice
				}{
					{flashName, "default", fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: 0.05}},
					{flashName, "", fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: 0.05}},
					{flashName, "vip", fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: 0.125}},
					{flashName, "auto", fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: 0.125}},
					{"synthetic-token-model", "default", fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: 3, OutputPerM: 12}},
					{"synthetic-unlisted-model", "default", fingerprint.SitePrice{Basis: fingerprint.SitePriceUnknown}},
				} {
					setTokenGroup(tc.tokenGroup)
					price, err := fingerprintSitePrice(tc.name, "default", tc.tokenGroup)
					require.NoError(t, err)
					assert.Equal(t, tc.want.Basis, price.Basis, tc)
					assert.InDelta(t, tc.want.PerCallUSD, price.PerCallUSD, 1e-9, tc)
					assert.InDelta(t, tc.want.InputPerM, price.InputPerM, 1e-9, tc)
					assert.InDelta(t, tc.want.OutputPerM, price.OutputPerM, 1e-9, tc)
				}
				// The site bills a special ratio of the user's group for a
				// token group, so the estimate does too.
				require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{"default":{"vip":4}}`))
				for tokenGroup, want := range map[string]float64{"vip": 0.2, "auto": 0.2, "default": 0.05} {
					price, err := fingerprintSitePrice(flashName, "default", tokenGroup)
					require.NoError(t, err)
					assert.InDelta(t, want, price.PerCallUSD, 1e-9, tokenGroup)
				}
				require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(previousGroupGroup))
				setTokenGroup("default")

				// Expression-billed names get a price too (read-only use of the
				// billing expression: a token expression at 1M prompt or
				// completion tokens, one fixed request price), so quick checks
				// can plan them; anything else stays unknown.
				previousBilling := config.GlobalConfig.ExportAllConfigs()
				t.Cleanup(func() {
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
						"billing_setting.billing_mode": previousBilling["billing_setting.billing_mode"],
						"billing_setting.billing_expr": previousBilling["billing_setting.billing_expr"]}))
					model.InvalidatePricingCache()
				})
				for _, tc := range []struct {
					expr string
					want fingerprint.SitePrice
				}{
					{`p * 2 + c * 8`, fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: 2, OutputPerM: 8}},
					{`tier("base", p * 2.5 + c * 15 + cr * 0.25)`, fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: 2.5, OutputPerM: 15}},
					{`len <= 200000 ? tier("short", p * 3 + c * 15) : tier("long", p * 6 + c * 22.5)`,
						fingerprint.SitePrice{Basis: fingerprint.SitePriceTokens, InputPerM: 3, OutputPerM: 15}},
					{`tier("request", fixed(0.02))`, fingerprint.SitePrice{Basis: fingerprint.SitePricePerCall, PerCallUSD: 0.02}},
					{`len <= 1000 ? tier("a", fixed(0.01)) : tier("b", fixed(0.02))`, fingerprint.SitePrice{Basis: fingerprint.SitePriceUnknown}},
					{`p * `, fingerprint.SitePrice{Basis: fingerprint.SitePriceUnknown}},
				} {
					mode, _ := common.Marshal(map[string]string{"synthetic-token-model": "tiered_expr"})
					exprs, _ := common.Marshal(map[string]string{"synthetic-token-model": tc.expr})
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
						"billing_setting.billing_mode": string(mode), "billing_setting.billing_expr": string(exprs)}))
					model.InvalidatePricingCache()
					for tokenGroup, ratio := range map[string]float64{"default": 1, "vip": 2.5} {
						price, err := fingerprintSitePrice("synthetic-token-model", "default", tokenGroup)
						require.NoError(t, err)
						assert.Equal(t, tc.want.Basis, price.Basis, tc.expr)
						assert.InDelta(t, tc.want.PerCallUSD*ratio, price.PerCallUSD, 1e-9, tc.expr)
						assert.InDelta(t, tc.want.InputPerM*ratio, price.InputPerM, 1e-9, tc.expr)
						assert.InDelta(t, tc.want.OutputPerM*ratio, price.OutputPerM, 1e-9, tc.expr)
					}
				}
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
					"billing_setting.billing_mode": previousBilling["billing_setting.billing_mode"],
					"billing_setting.billing_expr": previousBilling["billing_setting.billing_expr"]}))
				model.InvalidatePricingCache()

				// Quick checks: the start re-estimates and refuses a changed
				// total, unknown prices without their confirmation, a total
				// over today's quick budget, and a check already queued; a
				// start queues the task and no fingerprint run.
				quickBody := fmt.Sprintf(`{"target_ids":[%d],"path":"channels","check_set":"lite"`, flashID)
				_, r = serve(EstimateFingerprintQuickChecks, http.MethodPost, "/api/fingerprints/admin/quick-checks/estimate", quickBody+`}`, nil)
				require.True(t, r.Success, r.MessageKey)
				estimated := r.Data["items"].([]any)[0].(map[string]any)
				assert.Equal(t, [5]any{float64(1), float64(12), "per_call", "gemini-3.8-flash", ""},
					[5]any{estimated["channels"], estimated["requests_max"], estimated["price_basis"], estimated["claimed_model"], estimated["skip"]})
				assert.InDelta(t, 0.6, r.Data["total_usd"].(float64), 1e-9)
				startQuick := func(confirm string) reply {
					t.Helper()
					_, r := serve(StartFingerprintQuickChecks, http.MethodPost, "/api/fingerprints/admin/quick-checks", quickBody+confirm+`}`, nil)
					return r
				}
				r = startQuick(`,"confirm_usd":0.1`)
				assert.Equal(t, [3]any{false, "The estimate changed to {{amount}} USD; confirm again", map[string]any{"amount": "0.60"}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
				assert.InDelta(t, 0.6, r.Data["total_usd"].(float64), 1e-9, "the new estimate comes with the refusal")
				unpriced := deps
				unpriced.SitePrice = func(string, string, string) (fingerprint.SitePrice, error) {
					return fingerprint.SitePrice{Basis: fingerprint.SitePriceUnknown}, nil
				}
				fingerprint.Configure(unpriced)
				r = startQuick(`,"confirm_usd":0.6`)
				assert.Equal(t, [3]any{false, "{{count}} names have no price estimate; confirm them explicitly", map[string]any{"count": float64(1)}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
				fingerprint.Configure(deps)
				t.Cleanup(func() {
					require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "quick_check_daily_usd_budget": "1"}))
				})
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "quick_check_daily_usd_budget": "0.5"}))
				r = startQuick(`,"confirm_usd":0.6`)
				assert.Equal(t, [3]any{false, "Not enough quick-check budget today: {{left}} USD left, {{needed}} USD needed",
					map[string]any{"left": "0.50", "needed": "0.60"}}, [3]any{r.Success, r.MessageKey, r.MessageParams})
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{prefix + "quick_check_daily_usd_budget": "1"}))
				var quickRows int64
				require.NoError(t, db.Model(&model.FpQuickCheck{}).Count(&quickRows).Error)
				assert.Zero(t, quickRows, "a refused start queues nothing")
				r = startQuick(`,"confirm_usd":0.6`)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"Quick checks queued: {{count}}", map[string]any{"count": float64(1)}}, [2]any{r.MessageKey, r.MessageParams})
				checkIDs := r.Data["check_ids"].([]any)
				require.Len(t, checkIDs, 1)
				checkID := int64(checkIDs[0].(float64))
				quickTask, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintQuickCheck)
				require.NoError(t, err)
				assert.NotNil(t, quickTask, "the start queues the quick-check task")
				r = startQuick(`,"confirm_usd":0.6`)
				assert.Equal(t, [3]any{false, "Already being checked", map[string]any{"reason": fingerprint.QuickSkipAlreadyQueued}},
					[3]any{r.Success, r.MessageKey, r.MessageParams}, "a double submit")
				assert.Equal(t, fingerprint.QuickSkipAlreadyQueued, r.Data["items"].([]any)[0].(map[string]any)["skip"])
				r = call(GetFingerprintQuickCheck, http.MethodGet, ``, checkID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{model.FpQuickCheckStatusPending, flashName, float64(91)}, [3]any{r.Data["status"], r.Data["public_name"], r.Data["channel_id"]})
				r = call(CancelFingerprintQuickCheck, http.MethodPost, ``, checkID)
				assert.Equal(t, [2]any{true, "Cancelled"}, [2]any{r.Success, r.MessageKey})
				r = call(CancelFingerprintQuickCheck, http.MethodPost, ``, checkID)
				assert.Equal(t, [2]any{false, "Quick check {{id}} has already ended"}, [2]any{r.Success, r.MessageKey})
				require.NoError(t, db.Model(&model.FpRun{}).Where("audit_target_id = ?", flashID).Count(&runs).Error)
				assert.Zero(t, runs, "a quick check is never a fingerprint run")

				// One-click setup: apply creates the discriminator and the
				// reference on the vendor key, points the names at the key
				// and plans the registration; a repeat reuses everything; a
				// reference without prices is refused under USD caps.
				applyBody := func(key string, in, out float64, names string) string {
					return fmt.Sprintf(`{"model_key":%q,"vendor":"google","source_type":"openrouter","upstream_model":"google/%s",`+
						`"price_input_per_m":%g,"price_output_per_m":%g,"discriminator":{"model_key":"gemini-3.8-flash-lite",`+
						`"upstream_model":"google/gemini-3.8-flash-lite","price_input_per_m":0.1,"price_output_per_m":0.4},`+
						`"names":[%s],"audit_group":"default","options":{"layers":["l1"]}}`, key, key, in, out, names)
				}
				_, r = serve(ApplyFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/apply",
					applyBody("gemini-3.8-flash", 0.3, 2.5, `"`+flashName+`"`), nil)
				require.True(t, r.Success, r.MessageKey)
				flashRef := r.Data["reference"].(map[string]any)
				discRef := r.Data["discriminator"].(map[string]any)
				assert.Equal(t, [6]any{true, false, "vendor", "vendor", true, model.FpReferenceRoleDiscriminator},
					[6]any{flashRef["created"], flashRef["changed"], flashRef["key_source"], discRef["key_source"], discRef["created"], discRef["role"]})
				assert.NotContains(t, discRef, "changed")
				assert.Equal(t, []any{discRef["id"]}, flashRef["discriminator_ids"])
				pointed := r.Data["targets"].([]any)
				require.Len(t, pointed, 1)
				assert.Equal(t, [4]any{float64(flashID), false, false, true}, [4]any{pointed[0].(map[string]any)["id"], pointed[0].(map[string]any)["created"],
					pointed[0].(map[string]any)["enabled"], pointed[0].(map[string]any)["pending_enable"]}, "the disabled target is pointed at the key and waits again")
				flashPlan := r.Data["plan"].(map[string]any)
				assert.Len(t, flashPlan["hash"], 64)
				assert.Equal(t, [2]any{nil, nil}, [2]any{r.Data["baseline"], r.Data["plan_error"]})
				_, r = serve(ApplyFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/apply",
					applyBody("gemini-3.8-flash", 0.3, 2.5, `"`+flashName+`"`), nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [4]any{false, false, false, flashPlan["hash"]}, [4]any{r.Data["reference"].(map[string]any)["created"],
					r.Data["reference"].(map[string]any)["changed"], r.Data["discriminator"].(map[string]any)["created"], r.Data["plan"].(map[string]any)["hash"]},
					"a repeat changes nothing")
				_, r = serve(ApplyFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/apply",
					applyBody("gemini-3.8-ultra", 0, 0, ``), nil)
				assert.Equal(t, [2]any{false, "Reference prices must be above 0 while the daily caps are in USD"}, [2]any{r.Success, r.MessageKey})
				unpricedRef, err := model.GetFpReferenceByModelSource("gemini-3.8-ultra", fingerprint.SourceTypeOpenRouter)
				require.NoError(t, err)
				assert.Nil(t, unpricedRef)
				_, r = serve(ApplyFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/apply",
					applyBody("gemini-3.8-flash-lite", 0.1, 0.4, ``), nil)
				assert.Equal(t, [2]any{false, "A reference cannot be its own discriminator"}, [2]any{r.Success, r.MessageKey},
					"a model is never its own comparison model")
				_, r = serve(ApplyFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/apply",
					applyBody("gemini-3.8-pro", 1.25, 10, ``), nil)
				require.True(t, r.Success, r.MessageKey)
				proRef := r.Data["reference"].(map[string]any)
				proPlan := r.Data["plan"].(map[string]any)

				// Registering two plans at once: a changed hash refuses both
				// with the new plans and starts nothing; confirmed, the first
				// starts and the second waits in the queue.
				registerItem := func(ref, plan map[string]any, hash string) string {
					options, err := common.Marshal(plan["options"])
					require.NoError(t, err)
					return fmt.Sprintf(`{"reference_id":%d,"plan_hash":%q,"options":%s}`, int64(ref["id"].(float64)), hash, options)
				}
				total := flashPlan["cost_usd"].(float64) + proPlan["cost_usd"].(float64)
				registerBody := func(proHash string) string {
					return fmt.Sprintf(`{"items":[%s,%s],"confirm_total_usd":%g}`, registerItem(flashRef, flashPlan, flashPlan["hash"].(string)),
						registerItem(proRef, proPlan, proHash), total)
				}
				countRegistrations := func() int64 {
					t.Helper()
					var n int64
					require.NoError(t, db.Model(&model.FpRun{}).Where("kind = ? AND reference_id IN ?", model.FpRunKindBaseline,
						[]int64{int64(flashRef["id"].(float64)), int64(proRef["id"].(float64))}).Count(&n).Error)
					return n
				}
				_, r = serve(RegisterFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/register", registerBody(strings.Repeat("d", 64)), nil)
				assert.Equal(t, [2]any{false, "The estimate has changed, please review it again"}, [2]any{r.Success, r.MessageKey})
				assert.Len(t, r.Data["plans"], 2)
				registering, err = model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
				require.NoError(t, err)
				assert.Nil(t, registering, "a refused register starts nothing")
				assert.Zero(t, countRegistrations())
				assert.Empty(t, list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data)
				_, r = serve(RegisterFingerprintQuickSetup, http.MethodPost, "/api/fingerprints/admin/quick-setup/register", registerBody(proPlan["hash"].(string)), nil)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"Registration started; {{count}} more queued", map[string]any{"count": float64(1)}}, [2]any{r.MessageKey, r.MessageParams})
				assert.Equal(t, flashRef["id"], r.Data["started"].(map[string]any)["reference_id"])
				require.Len(t, r.Data["queued"], 1)
				queueID := int64(r.Data["queued"].([]any)[0].(float64))
				assert.Equal(t, int64(1), countRegistrations())
				queue := list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data
				require.Len(t, queue, 1)
				assert.Equal(t, [3]any{float64(queueID), "gemini-3.8-pro", model.FpRegQueueQueued},
					[3]any{queue[0].(map[string]any)["id"], queue[0].(map[string]any)["model_key"], queue[0].(map[string]any)["status"]})

				// The starter: nothing while a registration task is active;
				// then the next item on its confirmed hash; an item whose
				// plan changed is dropped with the reason; an item left
				// starting by a stopped node is queued again.
				finishRegistration := func() {
					t.Helper()
					task, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
					require.NoError(t, err)
					require.NotNil(t, task)
					require.NoError(t, db.Model(&model.SystemTask{}).Where("id = ?", task.ID).
						Updates(map[string]any{"status": model.SystemTaskStatusSucceeded, "active_key": nil}).Error)
				}
				queued := func(id int64) *model.FpRegistrationQueue {
					t.Helper()
					row, err := model.GetFpRegistrationQueue(id)
					require.NoError(t, err)
					return row
				}
				require.NoError(t, startNextQueuedRegistration(deps.Now().Unix()))
				assert.Equal(t, model.FpRegQueueQueued, queued(queueID).Status, "the first registration still runs")
				finishRegistration()
				require.NoError(t, startNextQueuedRegistration(deps.Now().Unix()))
				started := queued(queueID)
				assert.Equal(t, model.FpRegQueueStarted, started.Status)
				assert.NotZero(t, started.RunId)
				assert.Equal(t, int64(2), countRegistrations())
				finishRegistration()
				require.NoError(t, model.QueueFpRegistrations([]model.FpRegistrationQueue{{ReferenceId: int64(flashRef["id"].(float64)),
					PlanHash: strings.Repeat("e", 64), Options: `{"layers":["l1"]}`}}, deps.Now().Unix()))
				queue = list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data
				require.Len(t, queue, 1)
				droppedID := int64(queue[0].(map[string]any)["id"].(float64))
				require.NoError(t, startNextQueuedRegistration(deps.Now().Unix()))
				queue = list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data
				require.Len(t, queue, 1, "a dropped item is listed with its reason")
				assert.Equal(t, [3]any{float64(droppedID), model.FpRegQueueDropped, "The estimate has changed, please review it again"},
					[3]any{queue[0].(map[string]any)["id"], queue[0].(map[string]any)["status"], queue[0].(map[string]any)["error"].(map[string]any)["key"]})
				assert.Equal(t, int64(2), countRegistrations(), "a dropped item starts nothing")
				// Starting the reference's registration again dismisses its
				// dropped item, so the console stops asking to confirm it.
				var flashOptions fingerprint.RegistrationOptions
				optionsJSON, err := common.Marshal(flashPlan["options"])
				require.NoError(t, err)
				require.NoError(t, common.Unmarshal(optionsJSON, &flashOptions))
				flash, err := model.GetFpReference(int64(flashRef["id"].(float64)))
				require.NoError(t, err)
				again, err := planFingerprintRegistration(flash, flashOptions)
				require.NoError(t, err)
				_, _, err = startFingerprintRegistration(flash, again)
				require.NoError(t, err)
				assert.Equal(t, model.FpRegQueueCancelled, queued(droppedID).Status)
				assert.Empty(t, list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data)
				finishRegistration()
				require.NoError(t, model.QueueFpRegistrations([]model.FpRegistrationQueue{{ReferenceId: int64(proRef["id"].(float64)),
					PlanHash: proPlan["hash"].(string), Options: `{}`}}, deps.Now().Unix()))
				queue = list(ListFingerprintRegistrationQueue, "/api/fingerprints/admin/registration-queue").Data
				staleID := int64(findItem(queue, "status", model.FpRegQueueQueued)["id"].(float64))
				require.NoError(t, db.Model(&model.FpRegistrationQueue{}).Where("id = ?", staleID).
					Updates(map[string]any{"status": model.FpRegQueueStarting, "updated_at": deps.Now().Unix() - 601}).Error)
				_, _, err = service.EnqueueSystemTask(model.SystemTaskTypeFingerprintRegister, nil)
				require.NoError(t, err)
				require.NoError(t, startNextQueuedRegistration(deps.Now().Unix()))
				assert.Equal(t, model.FpRegQueueQueued, queued(staleID).Status, "a stale starting item is queued again")
				r = call(DeleteFingerprintRegistrationQueueItem, http.MethodDelete, ``, staleID)
				assert.Equal(t, [2]any{true, "Removed from the queue"}, [2]any{r.Success, r.MessageKey})
				r = call(DeleteFingerprintRegistrationQueueItem, http.MethodDelete, ``, staleID)
				assert.Equal(t, [2]any{true, "Removed from the queue"}, [2]any{r.Success, r.MessageKey}, "a repeated remove")
				require.NoError(t, db.Model(&model.FpRegistrationQueue{}).Where("id = ?", staleID).
					Update("status", model.FpRegQueueDropped).Error)
				r = call(DeleteFingerprintRegistrationQueueItem, http.MethodDelete, ``, staleID)
				assert.Equal(t, [2]any{true, "Removed from the queue"}, [2]any{r.Success, r.MessageKey})
				assert.Equal(t, model.FpRegQueueCancelled, queued(staleID).Status, "removing a dropped item dismisses it")
				require.NoError(t, db.Model(&model.FpRegistrationQueue{}).Where("id = ?", staleID).
					Update("status", model.FpRegQueueStarted).Error)
				r = call(DeleteFingerprintRegistrationQueueItem, http.MethodDelete, ``, staleID)
				assert.Equal(t, [3]any{false, "Queue item {{id}} has already started", map[string]any{"id": float64(staleID)}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
				r = call(DeleteFingerprintRegistrationQueueItem, http.MethodDelete, ``, staleID+1000)
				assert.Equal(t, [3]any{false, "Queue item {{id}} was not found", map[string]any{"id": float64(staleID + 1000)}},
					[3]any{r.Success, r.MessageKey, r.MessageParams})
			})
		})
	}
}

// setFingerprintLogTestKeys puts the test-only log signing key, an anchor
// key whose P-256 scalar is anchorSeed 32 times, and a data key in the
// environment for the rest of the test.
func setFingerprintLogTestKeys(t *testing.T, anchorSeed byte) {
	t.Helper()
	skey, _, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{1}, 32)), "log.example.test/fingerprint-log")
	require.NoError(t, err)
	anchorKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{anchorSeed}, 32))
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(anchorKey)
	require.NoError(t, err)
	for _, name := range []string{fingerprint.EnvLogSigningKeyFile, fingerprint.EnvLogPreviousSigningKey,
		fingerprint.EnvLogPreviousSigningKeyFile, fingerprint.EnvAnchorKeyFile} {
		t.Setenv(name, "")
	}
	t.Setenv(fingerprint.EnvLogSigningKey, skey)
	t.Setenv(fingerprint.EnvAnchorKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	t.Setenv(fingerprint.DataKeyEnv, strings.Repeat("ab", 32))
}
