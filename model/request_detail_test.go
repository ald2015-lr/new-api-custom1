package model

import (
	"errors"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// useRequestDetails gives the test the tables, two users and a server that records
// nobody.
func useRequestDetails(t *testing.T, dialect string) {
	t.Helper()
	useUsageDB(t, dialect)
	tables := []any{&RequestDetailUser{}, &RequestDetail{}, &SystemTask{}, &SystemTaskLock{}, &UserAccessToken{}, &UserSession{},
		&ExternalIdentityClaim{}, &TwoFA{}, &TwoFABackupCode{}, &AuthFlow{}, &PasskeyCredential{}, &UserOAuthBinding{}}
	require.NoError(t, DB.AutoMigrate(tables...))
	require.NoError(t, DB.AutoMigrate(tables...), "the next start")
	previous := requestDetailUsers.Load()
	requestDetailUsers.Store(nil)
	t.Cleanup(func() { requestDetailUsers.Store(previous) })
	require.NoError(t, DB.Create(&[]User{
		{Id: 1, Username: "alice", AffCode: "a", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1},
		{Id: 2, Username: "bob", AffCode: "b", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1},
	}).Error)
}

func requestDetailIds(t *testing.T, userId int) (ids []int64) {
	t.Helper()
	require.NoError(t, DB.Model(&RequestDetail{}).Where("user_id = ?", userId).Order("id").Pluck("id", &ids).Error)
	return ids
}

// What a client sent comes back as it was, whatever it is, and only by the queries
// that need it.
func TestRequestDetailTextsDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useRequestDetails(t, dialect)
			noise := make([]byte, 1<<20) // it does not compress
			random := rand.New(rand.NewSource(1))
			for i := range noise {
				noise[i] = byte(random.Intn(256))
			}
			request, response := string(noise), `{"content":"'世界🎉'\\ \x00 "}`
			detail := RequestDetail{UserId: 1, RequestId: "r1", Method: "POST", Path: "/v1/models/\x00\xff" + strings.Repeat("世", 300), UserAgent: "client\n" + strings.Repeat("x", 300),
				TokenName: "'; DROP TABLE users; --", ModelName: "Gemini_Pro!" + strings.Repeat("🎉", 300), ChannelName: "渠道\\", StatusCode: 200, Billed: true, Quota: 1 << 40, RequestType: "application/json"}
			require.NoError(t, SaveRequestDetail(&detail, []byte(request), []byte(response)))
			require.NoError(t, SaveRequestDetail(&RequestDetail{UserId: 1, RequestId: "r2", StatusCode: 500}, nil, nil))

			var statements []string
			require.NoError(t, DB.Callback().Query().After("gorm:query").Register("test:statements", func(tx *gorm.DB) {
				statements = append(statements, tx.Statement.SQL.String())
			}))
			t.Cleanup(func() { assert.NoError(t, DB.Callback().Query().Remove("test:statements")) })
			records, next, err := GetRequestDetails(t.Context(), common.RoleAdminUser, RequestDetailFilter{UserId: 1, Limit: 1, Status: "ok", Model: "i_pRO!🎉"})
			require.NoError(t, err)
			none, _, err := GetRequestDetails(t.Context(), common.RoleAdminUser, RequestDetailFilter{UserId: 1, Limit: 1, Model: "i%pro"})
			require.NoError(t, err)
			assert.Empty(t, none)
			_, err = GetRequestDetailUsers(t.Context(), common.RoleAdminUser)
			require.NoError(t, err)
			for _, statement := range statements {
				statement = strings.NewReplacer("`", "", `"`, "").Replace(statement)
				assert.NotContains(t, statement, "response,", "no list reads the texts")
				assert.NotContains(t, statement, "* FROM request_details", "no list reads the texts")
			}
			require.Len(t, records, 1)
			assert.Zero(t, next)
			assert.Equal(t, []any{"/v1/models/�" + strings.Repeat("世", 243), "client" + strings.Repeat("x", 114), "Gemini_Pro!" + strings.Repeat("🎉", 244), int64(1 << 40), "alice"},
				[]any{records[0].Path, records[0].UserAgent, records[0].ModelName, records[0].Quota, records[0].Username})

			found, err := GetRequestDetail(t.Context(), common.RoleAdminUser, 0, "r1")
			require.NoError(t, err)
			require.NotNil(t, found)
			assert.True(t, request == *found.Request)
			assert.Equal(t, response, *found.Response)
			found, err = GetRequestDetail(t.Context(), common.RoleAdminUser, found.Id+1, "")
			require.NoError(t, err)
			assert.Equal(t, [2]string{}, [2]string{*found.Request, *found.Response})
			found, err = GetRequestDetail(t.Context(), common.RoleCommonUser, 0, "r1")
			require.NoError(t, err)
			assert.Nil(t, found, "alice is not below this viewer")
		})
	}
}

func TestOldRequestDetailsAreDeletedDatabaseMatrix(t *testing.T) {
	previousMost, previousBatch := requestDetailsPerUser, requestDetailBatch
	requestDetailsPerUser, requestDetailBatch = 10, 4
	t.Cleanup(func() { requestDetailsPerUser, requestDetailBatch = previousMost, previousBatch })
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useRequestDetails(t, dialect)
			now := common.GetTimestamp()
			save := func(userId int, age int64) {
				require.NoError(t, SaveRequestDetail(&RequestDetail{UserId: userId, RequestId: "r", CreatedAt: now - age}, []byte("{}"), nil))
			}
			for range 9 {
				save(1, 7*24*60*60+5)
			}
			for range 10 {
				save(1, 7*24*60*60-60)
			}
			for range 23 {
				save(2, 0)
			}
			for range 5 {
				save(3, 0) // of a user who was deleted meanwhile
			}
			alice, bob := requestDetailIds(t, 1), requestDetailIds(t, 2)
			for range 2 {
				require.NoError(t, DeleteOldRequestDetails())
				assert.Equal(t, alice[9:], requestDetailIds(t, 1), "all of the last week")
				assert.Equal(t, bob[13:], requestDetailIds(t, 2), "the newest")
				assert.Empty(t, requestDetailIds(t, 3))
			}
			deleted, err := DeleteRequestDetails(2)
			require.NoError(t, err)
			assert.EqualValues(t, 10, deleted)
			assert.Len(t, requestDetailIds(t, 1), 10)
			assert.Empty(t, requestDetailIds(t, 2))
		})
	}
}

// Another server learns of each change from the sync topic. It goes on with what
// it knew while it cannot read the table. The account takes switch and records
// along when it is deleted.
func TestRequestDetailSwitchReachesEveryServerDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useRequestDetails(t, dialect)
			taskType := SyncTaskType(SyncTopicRequestDetails)
			// here runs what the other server does within seconds of a change.
			var applied int64
			elsewhere := &map[int]struct{}{}
			here := func(change func() error) (enabled []int) {
				t.Helper()
				require.NoError(t, change())
				revisions, err := GetLatestSystemTaskIDs([]string{taskType})
				require.NoError(t, err)
				own := requestDetailUsers.Load()
				requestDetailUsers.Store(elsewhere)
				if revisions[taskType] > applied {
					applied = revisions[taskType]
					require.NoError(t, LoadRequestDetailUsers())
				}
				elsewhere = requestDetailUsers.Load()
				for _, id := range []int{1, 2} {
					if RequestDetailEnabled(id) {
						enabled = append(enabled, id)
					}
				}
				requestDetailUsers.Store(own)
				return enabled
			}
			assert.False(t, RequestDetailEnabled(1))
			assert.Equal(t, []int{1}, here(func() error { return SetRequestDetail(1, true) }))
			assert.True(t, RequestDetailEnabled(1))
			assert.Equal(t, []int{1, 2}, here(func() error { return SetRequestDetail(2, true) }))
			assert.Equal(t, []int{2}, here(func() error { return SetRequestDetail(1, false) }))
			assert.Equal(t, []int{2}, here(func() error { return SetRequestDetail(1, false) }))
			assert.Equal(t, []int{1, 2}, here(func() error { return SetRequestDetail(1, true) }))

			// The switch and the word to the other servers are saved together.
			broken := errors.New("injected")
			require.NoError(t, DB.Callback().Create().Before("gorm:create").Register("test:fail", func(tx *gorm.DB) {
				if tx.Statement.Table == "system_tasks" {
					_ = tx.AddError(broken)
				}
			}))
			assert.ErrorIs(t, SetRequestDetail(1, false), broken)
			require.NoError(t, DB.Callback().Create().Remove("test:fail"))
			require.NoError(t, LoadRequestDetailUsers())
			assert.True(t, RequestDetailEnabled(1))

			for _, userId := range []int{1, 1, 2} {
				require.NoError(t, SaveRequestDetail(&RequestDetail{UserId: userId, RequestId: "r"}, []byte("{}"), nil))
			}
			assert.Equal(t, []int{2}, here(func() error { _, err := HardDeleteUserById(1); return err }))
			assert.Empty(t, requestDetailIds(t, 1))
			assert.Len(t, requestDetailIds(t, 2), 1)
			assert.Empty(t, here(func() error { _, err := DeleteUserById(2); return err }))
			assert.Empty(t, requestDetailIds(t, 2))
			var message *common.Message
			for _, userId := range []int{1, 2} {
				require.ErrorAs(t, SetRequestDetail(userId, true), &message)
				assert.Equal(t, "User does not exist", message.Key)
			}

			requestDetailUsers.Store(&map[int]struct{}{7: {}})
			require.NoError(t, DB.Migrator().DropTable(&RequestDetailUser{}))
			assert.Error(t, LoadRequestDetailUsers())
			assert.True(t, RequestDetailEnabled(7))
			assert.False(t, slices.ContainsFunc([]int{1, 2}, RequestDetailEnabled))
		})
	}
}
