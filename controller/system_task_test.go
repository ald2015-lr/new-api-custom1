package controller

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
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
			assert.Nil(t, deps.Fillers, "no filler source until pending decision 1")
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
				&model.FpAuditTarget{}, &model.FpRunRequest{}, &model.FpBudgetDay{}, &model.FpAdminNotice{}))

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
				skey, _, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{1}, 32)), "log.example.test/fingerprint-log")
				require.NoError(t, err)
				anchorKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{0x11}, 32))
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
				setFeature(true)

				// Before genesis the log tasks are off, an answer the schedule
				// keeps for a minute; genesis drops it at once.
				checkpoint := handlers[model.SystemTaskTypeFingerprintLogCheckpoint].(service.ScheduledSystemTaskHandler)
				require.False(t, checkpoint.Enabled())
				_, err = initFingerprintLog(context.Background())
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
		})
	}
}
