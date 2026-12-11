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
				&model.FpFillerCorpus{}, &model.FpFillerItem{}, &model.Token{}))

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

				setFeature(true)
				idle := map[string]bool{
					model.SystemTaskTypeFingerprintE2E: false, model.SystemTaskTypeFingerprintConfirm: false,
					model.SystemTaskTypeFingerprintChannelDiag: false, model.SystemTaskTypeFingerprintReference: true,
					model.SystemTaskTypeFingerprintMaintenance: true, model.SystemTaskTypeFingerprintPassive: true,
					model.SystemTaskTypeFingerprintLogCheckpoint: false, model.SystemTaskTypeFingerprintLogAnchor: false,
					model.SystemTaskTypeFingerprintBatchLifecycle: false,
				}
				enabled, intervals := schedule()
				assert.Equal(t, idle, enabled)
				assert.Equal(t, 10*time.Minute, intervals[model.SystemTaskTypeFingerprintE2E])
				assert.Equal(t, time.Hour, intervals[model.SystemTaskTypeFingerprintReference])
				assert.Equal(t, 15*time.Second, intervals[model.SystemTaskTypeFingerprintConfirm])
				assert.Equal(t, time.Hour, intervals[model.SystemTaskTypeFingerprintLogAnchor])

				// A manual audit of a disabled target is due within a minute:
				// the e2e task runs, every 15 s.
				target := &model.FpAuditTarget{ModelKey: "synthetic-model", AuditGroup: "default"}
				require.NoError(t, model.CreateFpAuditTarget(target))
				_, err := fingerprint.EnqueueManualAudit(target.Id, 0)
				require.NoError(t, err)
				idle[model.SystemTaskTypeFingerprintE2E] = true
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
					`{"model_key":"bad model","enabled":false}`:                         "Model name {{model}} is invalid",
					`{"model_key":"synthetic-stop-model","family":"other"}`:             "Vendor must be openai, anthropic or google",
					`{"model_key":"synthetic-stop-model","audit_protocol":"smtp"}`:      "Invalid parameters",
					`{"model_key":"synthetic-stop-model","audits_per_day":49}`:          "Field {{field}} must be between {{min}} and {{max}}",
					`{"model_key":"synthetic-stop-model","audit_interval_days":31}`:     "Field {{field}} must be between {{min}} and {{max}}",
					`{"model_key":"synthetic-stop-model","audit_group":"default"}`:      "Model {{model}} has no baseline that can be audited",
					`{"model_key":"synthetic-stop-model","unknown_field":true}`:         "Invalid request parameters: {{error}}",
					`{"model_key":"synthetic-stop-model","audit_group":"bad\u0001grp"}`: "Invalid parameters",
				} {
					r := call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					assert.Equal(t, [2]any{false, key}, [2]any{r.Success, r.MessageKey}, body)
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
				view, err := fingerprintAuditAccountView(firstAccount)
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
					r := call(GetFingerprintAdminStatus, http.MethodGet, ``, 0)
					require.True(t, r.Success, r.MessageKey)
					assert.Equal(t, true, r.Data["log"].(map[string]any)["initialized"])
					return r.Data["warnings"].([]any)
				}
				warnings := overview()
				assert.Subset(t, warnings, []any{fingerprint.OverviewWarningMethodWithoutAudit, fingerprint.OverviewWarningE2EBaseURLMissing,
					fingerprint.OverviewWarningFillersNotConfigured, fingerprint.OverviewWarningRootNoticeUnreachable})
				assert.NotContains(t, warnings, fingerprint.OverviewWarningLogNotInitialized)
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
				baselineIDs := map[string]int64{}
				for key, protocol := range map[string]fingerprint.Protocol{sharedKey: fingerprint.ProtocolOpenAIChat, "synthetic-gemini-model": fingerprint.ProtocolGemini} {
					baseline := &model.FpBaseline{ModelKey: key, SourceType: fingerprint.SourceTypeOpenRouter, ReferenceId: sharedRefID,
						Status: model.FpBaselineStatusActive, CapturedAt: now, Data: model.LongText(`{"protocol":"` + string(protocol) + `"}`), LogIndex: model.FpLogIndexNone}
					require.NoError(t, model.CreateFpBaseline(model.DB, baseline))
					baselineIDs[key] = baseline.Id
				}
				const siteName = "[S]" + sharedKey
				for body, want := range map[string][2]any{
					`{"model_key":"` + siteName + `","baseline_model_key":"bad key","enabled":false}`:                     {"Model name {{model}} is invalid", map[string]any{"model": "bad key"}},
					`{"model_key":"` + siteName + `","baseline_model_key":"synthetic-missing-model"}`:                     {"Model {{model}} has no baseline that can be audited", map[string]any{"model": "synthetic-missing-model"}},
					`{"model_key":"` + siteName + `","baseline_model_key":"synthetic-gemini-model"}`:                      {"Model name {{model}} cannot be audited on the Gemini protocol", map[string]any{"model": siteName}},
					`{"model_key":"` + siteName + `","baseline_model_key":"` + sharedKey + `","audit_protocol":"gemini"}`: {"Model name {{model}} cannot be audited on the Gemini protocol", map[string]any{"model": siteName}},
					`{"model_key":"` + siteName + `","relay":"yes"}`:                                                      {"Invalid request parameters: {{error}}", nil},
				} {
					r := call(CreateFingerprintAuditTarget, http.MethodPost, body, 0)
					if want[1] == nil {
						assert.Equal(t, [2]any{false, want[0]}, [2]any{r.Success, r.MessageKey}, body)
						continue
					}
					assert.Equal(t, [3]any{false, want[0], want[1]}, [3]any{r.Success, r.MessageKey, r.MessageParams}, body)
				}
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"synthetic-plain-name","baseline_model_key":"synthetic-gemini-model"}`, 0)
				require.True(t, r.Success, "a name of URL path characters goes on the Gemini path: %s", r.MessageKey)
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"synthetic-own-model","baseline_model_key":" synthetic-own-model ","enabled":false}`, 0)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{"", false}, [2]any{r.Data["baseline_model_key"], r.Data["relay"]}, "its own key is stored empty")
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"`+siteName+`","baseline_model_key":"`+sharedKey+`","audit_group":"default"}`, 0)
				require.True(t, r.Success, r.MessageKey)
				sharedID := int64(r.Data["id"].(float64))
				assert.Equal(t, [3]any{siteName, sharedKey, false}, [3]any{r.Data["public_name"], r.Data["baseline_model_key"], r.Data["relay"]})

				// The relay flag: shown at once in this node's summaries,
				// and kept by a PUT that leaves it out.
				summaryOf := func() fingerprint.PublicModelSummary {
					t.Helper()
					items, _, err := fingerprint.PublicModelSummaries(now)
					require.NoError(t, err)
					i := slices.IndexFunc(items, func(item fingerprint.PublicModelSummary) bool { return item.Name == siteName })
					require.GreaterOrEqual(t, i, 0)
					return items[i]
				}
				t.Cleanup(fingerprint.InvalidatePublicModelSummaries)
				assert.Equal(t, [2]any{false, fingerprint.PublicStateNotAudited}, [2]any{summaryOf().Relay, summaryOf().State})
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"relay":true}`, sharedID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [2]any{true, fingerprint.PublicStateRelay}, [2]any{summaryOf().Relay, summaryOf().State}, "not the cached build")
				r = call(UpdateFingerprintAuditTarget, http.MethodPut, `{"audits_per_day":2}`, sharedID)
				require.True(t, r.Success, r.MessageKey)
				assert.Equal(t, [3]any{true, sharedKey, float64(2)}, [3]any{r.Data["relay"], r.Data["baseline_model_key"], r.Data["audits_per_day"]})

				// The suggestion for a site name served by a channel that
				// maps it to the real model.
				const legacyName = "[L]" + sharedKey
				mapping := `{"` + legacyName + `":"` + sharedKey + `"}`
				require.NoError(t, db.Create(&model.Channel{Id: 90, Name: "synthetic-mapped-channel", Type: 1, Key: "synthetic-key", Group: "default",
					Models: legacyName, Status: common.ChannelStatusEnabled, ModelMapping: &mapping}).Error)
				require.NoError(t, db.Create(&model.Ability{Group: "default", Model: legacyName, ChannelId: 90, Enabled: true}).Error)
				r = call(CreateFingerprintAuditTarget, http.MethodPost, `{"model_key":"`+sharedKey+`","public_name":"`+legacyName+`","audit_group":"default"}`, 0)
				require.True(t, r.Success, r.MessageKey)
				legacyID := int64(r.Data["id"].(float64))
				_, r = serve(GetFingerprintTargetSuggestion, http.MethodGet, "/api/fingerprints/admin/target-suggestions?name="+url.QueryEscape(legacyName), ``, nil)
				require.True(t, r.Success, r.MessageKey)
				suggestion, err := common.Marshal(r.Data)
				require.NoError(t, err)
				assert.JSONEq(t, fmt.Sprintf(`{"name":%q,"stripped_name":%q,"served":true,"auditable":true,"not_auditable_reason":"","gemini_name_valid":false,
					"audit_group":"default","audit_account_active":true,
					"existing_target":{"id":%d,"model_key":%q,"baseline_model_key":"","legacy":true},"suggested_vendor":"google",
					"channels":[{"channel_id":90,"channel_name":"synthetic-mapped-channel","upstream_model":%q,"mapping_error":""}],
					"suggestions":[{"baseline_model_key":%q,"evidence":["channel_mapping","line_tag"],"channels":1,
						"references":[{"id":%d,"role":"reference","source_type":"openrouter","vendor":"google","upstream_model":"google/%s"}],
						"baseline":{"id":%d,"status":"active","fresh":true,"source_type":"openrouter","protocol":"openai_chat"},"sharing_targets":2}],
					"unmatched":[]}`, legacyName, sharedKey, legacyID, sharedKey, sharedKey, sharedKey, sharedRefID, sharedKey, baselineIDs[sharedKey]),
					string(suggestion))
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
				assert.Equal(t, [3]any{float64(90), "synthetic-mapped-channel", float64(channelRun.Id)},
					[3]any{channelRuns[0].(map[string]any)["channel_id"], channelRuns[0].(map[string]any)["channel_name"], channelRuns[0].(map[string]any)["run_id"]})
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
				var listedIDs []float64
				for _, item := range r.Data["items"].([]any) {
					listedIDs = append(listedIDs, item.(map[string]any)["id"].(float64))
					assert.NotContains(t, item, "audit", "the list carries no record")
				}
				assert.Equal(t, []float64{float64(channelRun.Id), float64(audited.Id)}, listedIDs)
				_, r = serve(ListFingerprintRuns, http.MethodGet, "/api/fingerprints/admin/runs?model_key="+strings.Repeat("m", 129), ``, nil)
				assert.Equal(t, [2]any{false, "Invalid parameters"}, [2]any{r.Success, r.MessageKey})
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
