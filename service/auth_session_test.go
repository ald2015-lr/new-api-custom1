package service

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func setupAuthSessionTestDB(t *testing.T) *model.User {
	t.Helper()
	previousDB, previousRedis := model.DB, common.RedisEnabled
	previousActiveLimit := common.UserSessionActiveLimit
	previousIssuanceLimit := common.UserSessionIssuanceLimit
	previousIssuanceWindow := common.UserSessionIssuanceWindowSeconds
	previousRevokedRetention := common.UserSessionRevokedRetentionDays
	previousAlertThreshold := common.UserSessionHourlyAlertThreshold
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}, &model.AuthFlow{}, &model.UserAccessToken{}))
	model.DB = db
	common.RedisEnabled = false
	common.UserSessionActiveLimit = common.DefaultUserSessionActiveLimit
	common.UserSessionIssuanceLimit = common.DefaultUserSessionIssuanceLimit
	common.UserSessionIssuanceWindowSeconds = int64(common.DefaultUserSessionIssuanceWindowSeconds)
	common.UserSessionRevokedRetentionDays = common.DefaultUserSessionRevokedRetentionDays
	common.UserSessionHourlyAlertThreshold = common.DefaultUserSessionHourlyAlertThreshold
	t.Cleanup(func() {
		model.DB = previousDB
		common.RedisEnabled = previousRedis
		common.UserSessionActiveLimit = previousActiveLimit
		common.UserSessionIssuanceLimit = previousIssuanceLimit
		common.UserSessionIssuanceWindowSeconds = previousIssuanceWindow
		common.UserSessionRevokedRetentionDays = previousRevokedRetention
		common.UserSessionHourlyAlertThreshold = previousAlertThreshold
		_ = sqlDB.Close()
	})
	user := &model.User{
		Username:    "session-user",
		Password:    "unused-password-hash",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Group:       "default",
		AuthVersion: 1,
	}
	require.NoError(t, db.Create(user).Error)
	return user
}

func useIndependentAuthSessionRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	previousRedisEnabled := common.RedisEnabled
	previousRDB := common.RDB
	previousSyncFrequency := common.SyncFrequency
	serverA := miniredis.RunT(t)
	serverB := miniredis.RunT(t)
	clientA := redis.NewClient(&redis.Options{Addr: serverA.Addr()})
	clientB := redis.NewClient(&redis.Options{Addr: serverB.Addr()})
	common.RedisEnabled = true
	common.SyncFrequency = 2
	common.RDB = clientA
	t.Cleanup(func() {
		_ = clientA.Close()
		_ = clientB.Close()
		common.RedisEnabled = previousRedisEnabled
		common.RDB = previousRDB
		common.SyncFrequency = previousSyncFrequency
	})
	return serverA, clientA, serverB, clientB
}

func cachedLoginSessionKey(t *testing.T, server *miniredis.Miniredis) string {
	t.Helper()
	for _, key := range server.Keys() {
		if strings.HasPrefix(key, "auth:session:") {
			return key
		}
	}
	require.FailNow(t, "login session was not cached")
	return ""
}

func TestCreateLoginSessionEnforcesActiveLimitAcrossAuthVersions(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	common.UserSessionActiveLimit = 50
	common.UserSessionIssuanceLimit = 100
	now := time.Now().Unix()
	rows := make([]model.UserSession, 0, 49)
	for i := range 49 {
		authVersion := user.AuthVersion
		if i == 0 {
			authVersion++
		}
		rows = append(rows, model.UserSession{
			SID:             fmt.Sprintf("active-limit-%02d", i),
			UserID:          user.Id,
			Version:         1,
			UserAuthVersion: authVersion,
			Status:          model.UserSessionStatusActive,
			RefreshHash:     fmt.Sprintf("hash-%02d", i),
			LoginMethod:     "password",
			CreatedAt:       now - int64(i),
			LastActiveAt:    now - int64(i),
			ExpiresAt:       now + 3600,
		})
	}
	require.NoError(t, model.DB.Create(&rows).Error)

	_, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err, "49 active sessions must allow creation of the 50th")

	_, err = CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, model.ErrUserSessionLimit)
	var count int64
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
	assert.Equal(t, int64(50), count)
}

func TestCreateLoginSessionEnforcesIssuanceLimitAcrossAllStatuses(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	common.UserSessionActiveLimit = 10
	common.UserSessionIssuanceLimit = 3
	common.UserSessionIssuanceWindowSeconds = 60
	now := time.Now().Unix()
	rows := []model.UserSession{
		{
			SID: "issuance-limit-revoked", UserID: user.Id, Version: 1, UserAuthVersion: user.AuthVersion + 1,
			Status: model.UserSessionStatusRevoked, RefreshHash: "hash-revoked", LoginMethod: "password",
			CreatedAt: now - 2, LastActiveAt: now - 2, ExpiresAt: now + 3600, RevokedAt: now - 1,
		},
		{
			SID: "issuance-limit-expired", UserID: user.Id, Version: 1, UserAuthVersion: user.AuthVersion,
			Status: model.UserSessionStatusActive, RefreshHash: "hash-expired", LoginMethod: "password",
			CreatedAt: now - 1, LastActiveAt: now - 1, ExpiresAt: now - 1,
		},
		{
			SID: "issuance-outside-effective-window", UserID: user.Id, Version: 1, UserAuthVersion: user.AuthVersion,
			Status: model.UserSessionStatusRevoked, RefreshHash: "hash-outside", LoginMethod: "password",
			CreatedAt: now - 61, LastActiveAt: now - 61, ExpiresAt: now + 3600, RevokedAt: now - 60,
		},
	}
	require.NoError(t, model.DB.Create(&rows).Error)

	_, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err, "rows outside the effective issuance window must not consume the limit")

	_, err = CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, model.ErrUserSessionIssuanceLimit)
	var count int64
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
	assert.Equal(t, int64(4), count)
}

func TestPasswordResetDoesNotClearSessionIssuanceHistory(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	common.UserSessionActiveLimit = 50
	common.UserSessionIssuanceLimit = 1
	email := "session-reset@example.com"
	require.NoError(t, model.DB.Model(user).Update("email", email).Error)

	_, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	require.NoError(t, model.ResetUserPasswordByEmail(email, "new-password"))

	_, err = CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, model.ErrUserSessionIssuanceLimit)
}

func TestCreateLoginSessionFailsClosedWhenLimitCountFails(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	forcedErr := errors.New("forced session count failure")
	callbackName := "test:fail_user_session_limit_count"
	callbackRegistered := true
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "user_sessions" {
			tx.AddError(forcedErr)
		}
	}))
	t.Cleanup(func() {
		if callbackRegistered {
			_ = model.DB.Callback().Query().Remove(callbackName)
		}
	})

	_, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, forcedErr)
	require.NoError(t, model.DB.Callback().Query().Remove(callbackName))
	callbackRegistered = false
	var count int64
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
	assert.Zero(t, count)
}

func TestCleanupAuthArtifactsAlertsBeforeDeletingHourlyIssuance(t *testing.T) {
	setupAuthSessionTestDB(t)
	common.UserSessionHourlyAlertThreshold = 2
	common.UserSessionIssuanceWindowSeconds = 1
	now := time.Now()
	boundaryRows := make([]model.UserSession, 0, 2)
	for i := range 2 {
		boundaryRows = append(boundaryRows, model.UserSession{
			SID: "hourly-boundary-" + string(rune('a'+i)), UserID: 1, Version: 1, UserAuthVersion: 1,
			Status: model.UserSessionStatusActive, RefreshHash: "hash", LoginMethod: "password",
			CreatedAt: now.Add(-2 * time.Second).Unix(), LastActiveAt: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(-time.Minute).Unix(),
		})
	}
	require.NoError(t, model.DB.Create(&boundaryRows).Error)

	var logBuffer bytes.Buffer
	common.LogWriterMu.Lock()
	previousErrorWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = previousErrorWriter
		common.LogWriterMu.Unlock()
	})

	cleanupAuthArtifacts()
	assert.Empty(t, logBuffer.String(), "the hourly alert uses a strict greater-than threshold")
	var count int64
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
	assert.Zero(t, count)

	exceededRows := make([]model.UserSession, 0, 3)
	for i := range 3 {
		exceededRows = append(exceededRows, model.UserSession{
			SID: "hourly-exceeded-" + string(rune('a'+i)), UserID: 1, Version: 1, UserAuthVersion: 1,
			Status: model.UserSessionStatusActive, RefreshHash: "hash", LoginMethod: "password",
			CreatedAt: now.Add(-2 * time.Second).Unix(), LastActiveAt: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(-time.Minute).Unix(),
		})
	}
	require.NoError(t, model.DB.Create(&exceededRows).Error)
	logBuffer.Reset()
	cleanupAuthArtifacts()
	assert.Contains(t, logBuffer.String(), "hourly user session issuance exceeded alert threshold")
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&count).Error)
	assert.Zero(t, count, "alerting must happen before expired rows are deleted")
}

func TestCleanupAuthArtifactsRemovesOnlyExpiredRecords(t *testing.T) {
	setupAuthSessionTestDB(t)
	now := time.Now()
	oldExpiry := now.Add(-25 * time.Hour)
	require.NoError(t, model.DB.Create(&model.UserSession{
		SID: "expired-session", UserID: 1, Version: 1, UserAuthVersion: 1,
		Status: model.UserSessionStatusActive, RefreshHash: "hash", LoginMethod: "password",
		CreatedAt: oldExpiry.Unix(), LastActiveAt: oldExpiry.Unix(), ExpiresAt: oldExpiry.Unix(),
	}).Error)
	require.NoError(t, model.DB.Create(&model.AuthFlow{
		TokenHash: "expired-flow", Purpose: model.AuthFlowPurposeTwoFALogin,
		ExpiresAt: now.Add(-(model.AuthFlowDefaultCleanupRetention + time.Hour)),
	}).Error)
	require.NoError(t, model.DB.Create(&model.AuthFlow{
		TokenHash: "recent-flow", Purpose: model.AuthFlowPurposeTwoFALogin,
		ExpiresAt: now.Add(time.Minute),
	}).Error)

	retention := time.Duration(common.UserSessionRevokedRetentionDays) * 24 * time.Hour
	for _, token := range []model.UserAccessToken{
		{Name: "past retention", TokenHash: "past-retention", ExpiresAt: now.Add(-retention - time.Hour).Unix()},
		{Name: "within retention", TokenHash: "within-retention", ExpiresAt: now.Add(-retention + time.Hour).Unix()},
		{Name: "never expires", TokenHash: "never-expires"},
	} {
		token.UserId = 1
		require.NoError(t, model.DB.Create(&token).Error)
	}

	cleanupAuthArtifacts()

	var sessionCount int64
	require.NoError(t, model.DB.Model(&model.UserSession{}).Count(&sessionCount).Error)
	assert.Zero(t, sessionCount)
	var flows []model.AuthFlow
	require.NoError(t, model.DB.Find(&flows).Error)
	require.Len(t, flows, 1)
	assert.Equal(t, "recent-flow", flows[0].TokenHash)
	var kept []string
	require.NoError(t, model.DB.Model(&model.UserAccessToken{}).Order("id").Pluck("token_hash", &kept).Error)
	assert.Equal(t, []string{"within-retention", "never-expires"}, kept)
}

func TestCleanupAuthArtifactsContinuesWithRevokedCleanupAfterExpiredBatchFailure(t *testing.T) {
	setupAuthSessionTestDB(t)
	now := time.Now()
	oldCreatedAt := now.Add(-8 * 24 * time.Hour).Unix()
	require.NoError(t, model.DB.Create(&[]model.UserSession{
		{
			SID: "failed-expired-cleanup", UserID: 1, Version: 1, UserAuthVersion: 1,
			Status: model.UserSessionStatusActive, RefreshHash: "hash-expired", LoginMethod: "password",
			CreatedAt: oldCreatedAt, LastActiveAt: oldCreatedAt, ExpiresAt: now.Add(-time.Minute).Unix(),
		},
		{
			SID: "independent-revoked-cleanup", UserID: 1, Version: 1, UserAuthVersion: 1,
			Status: model.UserSessionStatusRevoked, RefreshHash: "hash-revoked", LoginMethod: "password",
			CreatedAt: oldCreatedAt, LastActiveAt: oldCreatedAt, ExpiresAt: now.Add(time.Hour).Unix(),
			RevokedAt: now.Add(-8 * 24 * time.Hour).Unix(),
		},
	}).Error)

	forcedErr := errors.New("forced expired cleanup failure")
	callbackName := "test:fail_first_user_session_cleanup_batch"
	failedFirstDelete := false
	require.NoError(t, model.DB.Callback().Delete().Before("gorm:delete").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "user_sessions" && !failedFirstDelete {
			failedFirstDelete = true
			tx.AddError(forcedErr)
		}
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Delete().Remove(callbackName) })

	cleanupAuthArtifacts()

	var expired model.UserSession
	require.NoError(t, model.DB.First(&expired, "sid = ?", "failed-expired-cleanup").Error)
	var revoked model.UserSession
	assert.ErrorIs(t, model.DB.First(&revoked, "sid = ?", "independent-revoked-cleanup").Error, gorm.ErrRecordNotFound)
}

func TestLoginSessionCreateRefreshAndRevoke(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)

	bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	assert.NotEmpty(t, bundle.RefreshToken)
	identity, err := ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)
	_, cachedUser, err := ValidateLoginSession(identity)
	require.NoError(t, err)
	assert.Equal(t, user.Id, cachedUser.Id)
	require.NoError(t, RevokeByRefreshToken(bundle.Session.SID+".wrong-refresh-secret", "", "127.0.0.1", "logout"))
	_, _, err = ValidateLoginSession(identity)
	require.NoError(t, err, "a caller that only knows sid must not be able to revoke the session")

	refreshed, _, err := RefreshLoginSession(bundle.RefreshToken, bundle.Session.SID, "127.0.0.2", "test-agent-2")
	require.NoError(t, err)
	assert.NotEqual(t, bundle.RefreshToken, refreshed.RefreshToken)
	recovered, _, err := RefreshLoginSession(bundle.RefreshToken, bundle.Session.SID, "127.0.0.2", "test-agent-2")
	require.NoError(t, err)
	assert.Equal(t, refreshed.RefreshToken, recovered.RefreshToken, "a concurrent refresh must recover the winner's rotated token")

	_, _, err = RefreshLoginSession(refreshed.RefreshToken, "different-session", "127.0.0.2", "test-agent-2")
	assert.ErrorIs(t, err, ErrLoginSessionMismatch)

	require.NoError(t, RevokeByRefreshToken(refreshed.RefreshToken, refreshed.Session.SID, "127.0.0.1", "logout"))
	_, _, err = ValidateLoginSession(identity)
	assert.True(t, errors.Is(err, ErrLoginSessionRevoked))
}

// ageLoginSession moves the last hand-out of the current refresh token and the
// last activity of a session back by age, as if that much time had passed.
func ageLoginSession(t *testing.T, sid string, age time.Duration) {
	t.Helper()
	seconds := int64(age / time.Second)
	require.NoError(t, model.DB.Model(&model.UserSession{}).Where("sid = ?", sid).Updates(map[string]any{
		"previous_valid_until": gorm.Expr("previous_valid_until - ?", seconds),
		"last_active_at":       gorm.Expr("last_active_at - ?", seconds),
	}).Error)
}

// loginAndRotate signs the user in, refreshes rotations times, each time after
// the rotation interval, and returns the refresh tokens from the first to the
// current one, with the last bundle.
func loginAndRotate(t *testing.T, userID, rotations int) ([]string, *AuthBundle) {
	t.Helper()
	bundle, err := CreateLoginSession(userID, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	tokens := []string{bundle.RefreshToken}
	for range rotations {
		ageLoginSession(t, bundle.Session.SID, 2*RefreshRotationInterval)
		bundle, _, err = RefreshLoginSession(bundle.RefreshToken, "", "127.0.0.1", "test-agent")
		require.NoError(t, err)
		require.NotContains(t, tokens, bundle.RefreshToken)
		tokens = append(tokens, bundle.RefreshToken)
	}
	return tokens, bundle
}

func requireSignedIn(t *testing.T, bundle *AuthBundle) {
	t.Helper()
	identity, err := ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)
	_, _, err = ValidateLoginSession(identity)
	require.NoError(t, err)
}

func captureSysLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logBuffer bytes.Buffer
	common.LogWriterMu.Lock()
	previousWriter := gin.DefaultWriter
	gin.DefaultWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter = previousWriter
		common.LogWriterMu.Unlock()
	})
	return &logBuffer
}

// assertLogHoldsNoSessionSecrets checks that a log text names the session only by its
// short id and holds no refresh token, no digest and no access token.
func assertLogHoldsNoSessionSecrets(t *testing.T, logged string, bundle *AuthBundle, refreshTokens ...string) {
	t.Helper()
	assert.Contains(t, logged, model.ShortSessionID(bundle.Session.SID))
	assert.NotContains(t, logged, bundle.Session.SID)
	assert.NotContains(t, logged, bundle.AccessToken)
	for _, token := range refreshTokens {
		_, secret, ok := splitRefreshToken(token)
		require.True(t, ok)
		assert.NotContains(t, logged, secret)
		assert.NotContains(t, logged, hashRefreshSecret(secret))
	}
}

func TestRefreshAfterALostResponseKeepsTheUserSignedIn(t *testing.T) {
	for _, away := range []time.Duration{35 * time.Second, time.Hour, 24 * time.Hour, 29 * 24 * time.Hour} {
		t.Run(away.String(), func(t *testing.T) {
			useTestSessionSecret(t)
			user := setupAuthSessionTestDB(t)
			tokens, lost := loginAndRotate(t, user.Id, 1)
			sid := lost.Session.SID
			logged := captureSysLog(t)

			// The browser never stored tokens[1] and comes back with tokens[0].
			ageLoginSession(t, sid, away)
			for range 3 {
				again, _, err := RefreshLoginSession(tokens[0], "", "127.0.0.1", "test-agent")
				require.NoError(t, err)
				assert.Equal(t, tokens[1], again.RefreshToken)
				assert.Equal(t, lost.Session.ExpiresAt, again.Session.ExpiresAt, "the session must not live longer because of it")
				requireSignedIn(t, again)
			}
			assert.Equal(t, 1, strings.Count(logged.String(), "the client at 127.0.0.1 did not keep the refresh token"))
			assertLogHoldsNoSessionSecrets(t, logged.String(), lost, tokens...)
			stored, err := model.GetUserSessionBySID(sid)
			require.NoError(t, err)
			assert.InDelta(t, time.Now().Unix(), stored.LastActiveAt, 5, "the device list must show the visit")

			// The successor was handed out again just now, so using it does not
			// rotate it: losing this cookie write as well must not end the session.
			quick, _, err := RefreshLoginSession(tokens[1], "", "127.0.0.1", "test-agent")
			require.NoError(t, err)
			assert.Equal(t, tokens[1], quick.RefreshToken)
			_, _, err = RefreshLoginSession(tokens[0], "", "127.0.0.1", "test-agent")
			require.NoError(t, err)

			ageLoginSession(t, sid, RefreshRotationInterval)
			next, _, err := RefreshLoginSession(tokens[1], "", "127.0.0.1", "test-agent")
			require.NoError(t, err)
			assert.NotContains(t, tokens, next.RefreshToken)
			requireSignedIn(t, next)
		})
	}
}

// A token that is handed out again inside the replay window leaves no trace in
// the row, so the rotation interval has to cover that time as well.
func TestRefreshKeepsATokenForAMinuteAfterHandingItOutAgain(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	tokens, lost := loginAndRotate(t, user.Id, 1)
	ageLoginSession(t, lost.Session.SID, RefreshReplayWindow-5*time.Second)
	again, _, err := RefreshLoginSession(tokens[0], "", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	require.Equal(t, tokens[1], again.RefreshToken)

	ageLoginSession(t, lost.Session.SID, time.Minute)
	reloaded, _, err := RefreshLoginSession(tokens[1], "", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	assert.Equal(t, tokens[1], reloaded.RefreshToken, "a browser killed now may still have only the token before this one on disk")
}

func TestRefreshWithAnOlderTokenRevokesTheSession(t *testing.T) {
	tests := []struct {
		rotations int
		redis     bool
	}{
		{rotations: 2},
		{rotations: 5},
		{rotations: 70},
		{rotations: 2, redis: true},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%d rotations, redis %t", tc.rotations, tc.redis), func(t *testing.T) {
			useTestSessionSecret(t)
			user := setupAuthSessionTestDB(t)
			if tc.redis {
				useRestartRedis(t)
			}
			tokens, live := loginAndRotate(t, user.Id, tc.rotations)
			requireSignedIn(t, live)
			ageLoginSession(t, live.Session.SID, time.Hour)
			logged := captureSysLog(t)

			_, _, err := RefreshLoginSession(tokens[0], "", "192.0.2.7", "other-agent")
			assert.ErrorIs(t, err, ErrLoginSessionRevoked)

			stored, err := model.GetUserSessionBySID(live.Session.SID)
			require.NoError(t, err)
			assert.Equal(t, model.UserSessionStatusRevoked, stored.Status)
			assert.Equal(t, "refresh_reuse", stored.RevokedReason)
			identity, err := ParseAccessToken(live.AccessToken)
			require.NoError(t, err)
			_, _, err = ValidateLoginSession(identity)
			assert.ErrorIs(t, err, ErrLoginSessionRevoked, "the access token must stop working at once")
			for _, token := range tokens[len(tokens)-2:] {
				_, _, err = RefreshLoginSession(token, "", "127.0.0.1", "test-agent")
				assert.ErrorIs(t, err, ErrLoginSessionRevoked)
			}
			assert.Equal(t, 1, strings.Count(logged.String(), "revoked (refresh_reuse)"))
			assert.Contains(t, logged.String(), fmt.Sprintf("a refresh token from %d rotations ago was presented from 192.0.2.7", tc.rotations))
			assertLogHoldsNoSessionSecrets(t, logged.String(), live, tokens...)
		})
	}
}

func TestRefreshWithAnUnknownTokenNeverRevokes(t *testing.T) {
	randomSecret := func(_ *testing.T, tokens []string) string {
		sid, _, _ := splitRefreshToken(tokens[0])
		return sid + "." + strings.Repeat("x", 64)
	}
	tests := []struct {
		name      string
		rotations int
		present   func(t *testing.T, tokens []string) string
	}{
		{name: "random secret", rotations: 2, present: randomSecret},
		{name: "random secret, session never rotated", present: randomSecret},
		{name: "token of another session", rotations: 2, present: func(t *testing.T, tokens []string) string {
			sid, _, _ := splitRefreshToken(tokens[0])
			stored, err := model.GetUserSessionBySID(sid)
			require.NoError(t, err)
			others, _ := loginAndRotate(t, stored.UserID, 2)
			_, secret, _ := splitRefreshToken(others[0])
			return sid + "." + secret
		}},
		{name: "older than the search goes back", rotations: 1, present: func(t *testing.T, tokens []string) string {
			sid, secret, _ := splitRefreshToken(tokens[0])
			for range maxRefreshTokenAncestry + 1 {
				secret = deriveNextRefreshSecret(sid, secret)
			}
			require.NoError(t, model.DB.Model(&model.UserSession{}).Where("sid = ?", sid).Updates(map[string]any{
				"previous_refresh_hash": strings.Repeat("a", 64),
				"refresh_hash":          hashRefreshSecret(secret),
			}).Error)
			return tokens[0]
		}},
		{name: "signing key changed", rotations: 2, present: func(_ *testing.T, tokens []string) string {
			common.SessionSecret = "another-session-secret-with-sufficient-entropy"
			return tokens[0]
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			useTestSessionSecret(t)
			user := setupAuthSessionTestDB(t)
			tokens, live := loginAndRotate(t, user.Id, tc.rotations)
			token := tc.present(t, tokens)
			ageLoginSession(t, live.Session.SID, time.Hour)

			_, _, err := RefreshLoginSession(token, "", "127.0.0.1", "test-agent")
			assert.ErrorIs(t, err, ErrRefreshTokenInvalid)
			require.NoError(t, RevokeByRefreshToken(token, "", "127.0.0.1", "logout"))
			stored, err := model.GetUserSessionBySID(live.Session.SID)
			require.NoError(t, err)
			assert.Equal(t, model.UserSessionStatusActive, stored.Status)
			assert.Zero(t, stored.RevokedAt)
		})
	}
}

func TestEndedSessionRefusesEveryRefreshToken(t *testing.T) {
	endings := map[string]func(t *testing.T, user *model.User, sid string){
		"expired": func(t *testing.T, _ *model.User, sid string) {
			require.NoError(t, model.DB.Model(&model.UserSession{}).Where("sid = ?", sid).Update("expires_at", time.Now().Unix()).Error)
		},
		"revoked": func(t *testing.T, user *model.User, sid string) {
			revoked, err := model.RevokeUserSession(user.Id, sid, "user_revoked")
			require.NoError(t, err)
			require.True(t, revoked)
		},
		"user disabled": func(t *testing.T, user *model.User, _ string) {
			require.NoError(t, model.DB.Model(user).Update("status", common.UserStatusDisabled).Error)
		},
		"security change": func(t *testing.T, user *model.User, _ string) {
			_, err := model.BumpUserAuthVersion(user.Id)
			require.NoError(t, err)
		},
	}
	for name, end := range endings {
		for back, token := range []string{"current", "previous", "older"} {
			t.Run(name+"/"+token, func(t *testing.T) {
				useTestSessionSecret(t)
				user := setupAuthSessionTestDB(t)
				tokens, live := loginAndRotate(t, user.Id, 2)
				ageLoginSession(t, live.Session.SID, time.Hour)
				end(t, user, live.Session.SID)

				_, _, err := RefreshLoginSession(tokens[len(tokens)-1-back], "", "127.0.0.1", "test-agent")
				assert.ErrorIs(t, err, ErrLoginSessionRevoked)
			})
		}
	}
}

// Another request changes the session while a refresh of it is in progress.
func TestRefreshWhileTheSessionChanges(t *testing.T) {
	revoke := func(t *testing.T, session *model.UserSession) {
		revoked, err := model.RevokeUserSession(session.UserID, session.SID, "user_revoked")
		assert.NoError(t, err)
		assert.True(t, revoked)
	}
	keepThroughASecurityChange := func(t *testing.T, session *model.UserSession) {
		authVersion, err := model.BumpUserAuthVersion(session.UserID)
		assert.NoError(t, err)
		_, err = model.AdvanceUserSessionAuthVersion(session.UserID, session.SID, session.Version, session.UserAuthVersion, authVersion)
		assert.NoError(t, err)
	}
	tests := []struct {
		name          string
		afterRotation bool // otherwise between the checks of the session and its rotation
		change        func(t *testing.T, session *model.UserSession)
		wantErr       error
	}{
		{name: "revoked before the rotation", change: revoke, wantErr: ErrLoginSessionRevoked},
		{name: "revoked after the rotation", afterRotation: true, change: revoke, wantErr: ErrLoginSessionRevoked},
		{name: "kept through a security change after the rotation", afterRotation: true, change: keepThroughASecurityChange},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			useTestSessionSecret(t)
			user := setupAuthSessionTestDB(t)
			useRestartRedis(t)
			login, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
			require.NoError(t, err)
			before, err := model.GetUserSessionBySID(login.Session.SID)
			require.NoError(t, err)

			changed := false
			changeOnce := func(table string) func(tx *gorm.DB) {
				return func(tx *gorm.DB) {
					if tx.Statement.Table == table && !changed {
						changed = true
						tc.change(t, before)
					}
				}
			}
			const callbackName = "test:change_the_session"
			if tc.afterRotation {
				require.NoError(t, model.DB.Callback().Update().After("gorm:update").Register(callbackName, changeOnce("user_sessions")))
			} else {
				require.NoError(t, model.DB.Callback().Query().After("gorm:query").Register(callbackName, changeOnce("users")))
			}

			refreshed, _, err := RefreshLoginSession(login.RefreshToken, "", "127.0.0.1", "test-agent")
			require.True(t, changed)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err, "the session is still active: refusing would sign the user out")
			requireSignedIn(t, refreshed)
			next, _, err := RefreshLoginSession(refreshed.RefreshToken, "", "127.0.0.1", "test-agent")
			require.NoError(t, err, "the token handed out must be the current one")
			requireSignedIn(t, next)
		})
	}
}

func TestRefreshOvertakenByRotationsIsARaceNotReuse(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	tokens, live := loginAndRotate(t, user.Id, 2)
	// The current token was issued after this request arrived.
	ageLoginSession(t, live.Session.SID, -10*time.Second)

	_, _, err := RefreshLoginSession(tokens[0], "", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, ErrRefreshRace)
	status, code := AuthSessionErrorCode(err)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "AUTH_REFRESH_RACE", code)

	stored, err := model.GetUserSessionBySID(live.Session.SID)
	require.NoError(t, err)
	_, secret, _ := splitRefreshToken(tokens[0])
	issuedAt := stored.PreviousValidUntil - int64(RefreshReplayWindow/time.Second)
	assert.ErrorIs(t, refuseUnmatchedRefreshToken(stored, secret, "127.0.0.1", issuedAt), ErrRefreshRace, "arriving in the same second is not reuse")
	requireSignedIn(t, live)
	assert.ErrorIs(t, refuseUnmatchedRefreshToken(stored, secret, "127.0.0.1", issuedAt+1), ErrLoginSessionRevoked)
}

func TestRefreshReportsADatabaseFailureInsteadOfAnInvalidToken(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	forcedErr := errors.New("forced session lookup failure")
	callbackName := "test:fail_user_session_lookup"
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "user_sessions" {
			tx.AddError(forcedErr)
		}
	}))

	_, _, err = RefreshLoginSession(bundle.RefreshToken, "", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, forcedErr)
	assert.NotErrorIs(t, err, ErrRefreshTokenInvalid)
	status, code := AuthSessionErrorCode(err)
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Equal(t, "AUTH_INTERNAL_ERROR", code)

	require.NoError(t, model.DB.Callback().Query().Remove(callbackName))
	_, _, err = RefreshLoginSession(bundle.RefreshToken, "", "127.0.0.1", "test-agent")
	require.NoError(t, err, "the token must work again once the database is back")
}

// refreshInParallel presents one refresh token in 20 requests at once, requires
// every one to succeed with the same token and returns it.
func refreshInParallel(t *testing.T, token string) string {
	t.Helper()
	const requests = 20
	bundles, errs := make([]*AuthBundle, requests), make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			bundles[i], _, errs[i] = RefreshLoginSession(token, "", "127.0.0.1", "test-agent")
		})
	}
	wg.Wait()
	for i := range requests {
		require.NoError(t, errs[i])
		require.Equal(t, bundles[0].RefreshToken, bundles[i].RefreshToken)
	}
	return bundles[0].RefreshToken
}

// TestRefreshTokenRotationDatabaseMatrix runs on a SQLite file, and on the MySQL
// and PostgreSQL databases that TEST_MYSQL_DSN and TEST_POSTGRES_DSN name.
func TestRefreshTokenRotationDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "refresh.db") + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_txlock=immediate")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			useTestSessionSecret(t)
			setupAuthSessionTestDB(t)
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			previousType := common.MainDatabaseType()
			model.DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				common.SetMainDatabaseType(previousType)
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}))
			var version string
			versionQuery := "SELECT version()"
			if dialect == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)
			user := &model.User{
				Username: "refresh-matrix-user", AffCode: "refresh-matrix", Password: "unused-password-hash",
				Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1,
			}
			require.NoError(t, db.Create(user).Error)
			t.Cleanup(func() {
				assert.NoError(t, db.Where("user_id = ?", user.Id).Delete(&model.UserSession{}).Error)
				assert.NoError(t, db.Unscoped().Delete(user).Error)
			})
			revokedReason := func(sid string) string {
				stored, err := model.GetUserSessionBySID(sid)
				require.NoError(t, err)
				return stored.RevokedReason
			}

			t.Run("parallel requests and a lost response", func(t *testing.T) {
				login, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
				require.NoError(t, err)
				sid, secret, _ := splitRefreshToken(login.RefreshToken)
				successor := sid + "." + deriveNextRefreshSecret(sid, secret)
				assert.Equal(t, successor, refreshInParallel(t, login.RefreshToken), "20 requests are one rotation")
				ageLoginSession(t, sid, time.Hour)
				logged := captureSysLog(t)
				assert.Equal(t, successor, refreshInParallel(t, login.RefreshToken), "an hour later the lost successor is handed out again")
				assert.Equal(t, 1, strings.Count(logged.String(), "did not keep the refresh token"), "20 requests are one late hand-out")
				_, successorSecret, _ := splitRefreshToken(successor)
				stored, err := model.GetUserSessionBySID(sid)
				require.NoError(t, err)
				assert.Equal(t, model.UserSessionStatusActive, stored.Status)
				assert.Equal(t, hashRefreshSecret(secret), stored.PreviousRefreshHash)
				assert.Equal(t, hashRefreshSecret(successorSecret), stored.RefreshHash)
				assert.InDelta(t, time.Now().Unix(), stored.LastActiveAt, 30)
			})
			t.Run("older token", func(t *testing.T) {
				tokens, live := loginAndRotate(t, user.Id, 2)
				ageLoginSession(t, live.Session.SID, time.Hour)
				_, _, err := RefreshLoginSession(tokens[0], "", "127.0.0.1", "test-agent")
				assert.ErrorIs(t, err, ErrLoginSessionRevoked)
				assert.Equal(t, "refresh_reuse", revokedReason(live.Session.SID))
			})
			t.Run("logout with the previous token", func(t *testing.T) {
				tokens, live := loginAndRotate(t, user.Id, 2)
				ageLoginSession(t, live.Session.SID, time.Hour)
				require.NoError(t, RevokeByRefreshToken(tokens[1], "", "127.0.0.1", "logout"))
				assert.Equal(t, "logout", revokedReason(live.Session.SID))
			})
			t.Run("logout with an older token", func(t *testing.T) {
				tokens, live := loginAndRotate(t, user.Id, 2)
				ageLoginSession(t, live.Session.SID, time.Hour)
				logged := captureSysLog(t)
				require.NoError(t, RevokeByRefreshToken(tokens[0], "", "192.0.2.7", "logout"))
				assert.Equal(t, "refresh_reuse", revokedReason(live.Session.SID))
				assert.Equal(t, 1, strings.Count(logged.String(), "a refresh token from 2 rotations ago was presented from 192.0.2.7"))
				_, _, err := RefreshLoginSession(live.RefreshToken, "", "127.0.0.1", "test-agent")
				assert.ErrorIs(t, err, ErrLoginSessionRevoked, "signing out must end the session for whoever holds the newer token")
			})
			t.Run("security change", func(t *testing.T) {
				tokens, live := loginAndRotate(t, user.Id, 1)
				identity, err := ParseAccessToken(live.AccessToken)
				require.NoError(t, err)
				_, err = AdvanceCurrentSessionSecurity(identity, "password_changed")
				require.NoError(t, err)
				_, _, err = RefreshLoginSession(tokens[0], "", "192.0.2.7", "other-agent")
				assert.ErrorIs(t, err, ErrRefreshTokenInvalid, "a copy of the previous token must not outlive the change")
				kept, _, err := RefreshLoginSession(live.RefreshToken, "", "127.0.0.1", "test-agent")
				require.NoError(t, err, "the browser that made the change stays signed in")
				requireSignedIn(t, kept)
			})
			// MySQL finds the row under these spellings too, so a rotation with one
			// of them would leave the browser's own cookie outside the chain.
			for name, respell := range map[string]func(sid string) string{
				"upper case": strings.ToUpper,
				"padded":     func(sid string) string { return "\x01" + sid + "\x02" },
			} {
				t.Run("session id in another spelling, "+name, func(t *testing.T) {
					_, live := loginAndRotate(t, user.Id, 1)
					sid, secret, _ := splitRefreshToken(live.RefreshToken)
					ageLoginSession(t, sid, time.Hour)
					respelled := respell(sid) + "." + secret
					_, _, err := RefreshLoginSession(respelled, "", "192.0.2.7", "other-agent")
					assert.ErrorIs(t, err, ErrRefreshTokenInvalid)
					require.NoError(t, RevokeByRefreshToken(respelled, "", "127.0.0.1", "logout"))
					stored, err := model.GetUserSessionBySID(sid)
					require.NoError(t, err)
					assert.Equal(t, model.UserSessionStatusActive, stored.Status)
					assert.Equal(t, hashRefreshSecret(secret), stored.RefreshHash, "nothing was rotated")
				})
			}
		})
	}
}

func TestIndependentRedisSessionRevokeConvergesAfterCacheTTL(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	_, clientA, serverB, clientB := useIndependentAuthSessionRedis(t)

	common.RDB = clientA
	bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "node-a")
	require.NoError(t, err)
	identity, err := ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)

	common.RDB = clientB
	_, _, err = ValidateLoginSession(identity)
	require.NoError(t, err)
	assert.NotEmpty(t, cachedLoginSessionKey(t, serverB), "node B must hold its own session cache entry")

	common.RDB = clientA
	require.NoError(t, RevokeByRefreshToken(bundle.RefreshToken, bundle.Session.SID, "127.0.0.1", "logout"))

	serverB.FastForward(3 * time.Second)
	common.RDB = clientB
	_, _, err = ValidateLoginSession(identity)
	assert.ErrorIs(t, err, ErrLoginSessionRevoked)
}

func TestIndependentRedisAuthVersionAdvanceConvergesAfterCacheTTL(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	_, clientA, serverB, clientB := useIndependentAuthSessionRedis(t)

	common.RDB = clientA
	bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "node-a")
	require.NoError(t, err)
	oldIdentity, err := ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)

	common.RDB = clientB
	_, _, err = ValidateLoginSession(oldIdentity)
	require.NoError(t, err)
	cacheKey := cachedLoginSessionKey(t, serverB)
	version := serverB.HGet(cacheKey, "Version")
	assert.Equal(t, "1", version, "node B must hold the pre-rotation session version")

	common.RDB = clientA
	rotated, err := AdvanceCurrentSessionSecurity(oldIdentity, "security_update")
	require.NoError(t, err)
	newIdentity, err := ParseAccessToken(rotated.AccessToken)
	require.NoError(t, err)
	assert.Greater(t, newIdentity.SessionVersion, oldIdentity.SessionVersion)
	assert.Greater(t, newIdentity.UserAuthVersion, oldIdentity.UserAuthVersion)

	serverB.FastForward(3 * time.Second)
	common.RDB = clientB
	_, _, err = ValidateLoginSession(newIdentity)
	require.NoError(t, err)
	_, _, err = ValidateLoginSession(oldIdentity)
	assert.ErrorIs(t, err, ErrLoginSessionRevoked)
}

// Another server whose Redis is still behind asks the database before it ends
// a session: the one that a security change on the first server kept stays
// signed in there at once, and one that the change left behind is refused.
func TestIndependentRedisRefreshKeepsASessionTheOtherServerAdvanced(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	_, clientA, _, clientB := useIndependentAuthSessionRedis(t)

	common.RDB = clientA
	kept, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "kept")
	require.NoError(t, err)
	keptIdentity, err := ParseAccessToken(kept.AccessToken)
	require.NoError(t, err)
	left, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "left behind")
	require.NoError(t, err)
	common.RDB = clientB
	for _, bundle := range []*AuthBundle{kept, left} {
		identity, err := ParseAccessToken(bundle.AccessToken)
		require.NoError(t, err)
		_, _, err = ValidateLoginSession(identity)
		require.NoError(t, err)
	}

	common.RDB = clientA
	authVersion, err := model.BumpUserAuthVersion(user.Id)
	require.NoError(t, err)
	_, err = model.AdvanceUserSessionAuthVersion(user.Id, kept.Session.SID, keptIdentity.SessionVersion, keptIdentity.UserAuthVersion, authVersion)
	require.NoError(t, err)

	common.RDB = clientB
	refreshed, _, err := RefreshLoginSession(kept.RefreshToken, "", "127.0.0.1", "kept")
	require.NoError(t, err)
	requireSignedIn(t, refreshed)
	_, _, err = RefreshLoginSession(left.RefreshToken, "", "127.0.0.1", "left behind")
	assert.ErrorIs(t, err, ErrLoginSessionRevoked)
	stored, err := model.GetUserSessionBySID(left.Session.SID)
	require.NoError(t, err)
	assert.Equal(t, model.UserSessionStatusRevoked, stored.Status)
}

func TestUserAuthVersionInvalidatesExistingSession(t *testing.T) {
	useTestSessionSecret(t)
	user := setupAuthSessionTestDB(t)
	bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
	require.NoError(t, err)
	identity, err := ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)

	_, err = model.BumpUserAuthVersion(user.Id)
	require.NoError(t, err)
	_, _, err = ValidateLoginSession(identity)
	assert.ErrorIs(t, err, ErrLoginSessionRevoked)
	_, err = CreateLoginSessionAtAuthVersion(user.Id, identity.UserAuthVersion, "2fa", "127.0.0.1", "test-agent")
	assert.ErrorIs(t, err, ErrLoginSessionRevoked, "a pending 2FA flow must not survive an auth-version change")
}

// startWithoutSessionSecretEnv runs what a process start without SESSION_SECRET
// and CRYPTO_SECRET does to the secrets: InitEnv leaves one random key for both,
// then model.InitSessionSecret decides the login signing key.
func startWithoutSessionSecretEnv(t *testing.T, random string) {
	t.Helper()
	common.SessionSecret, common.CryptoSecret = random, random
	common.SessionSecretSource = common.SessionSecretSourceRandom
	common.CryptoSecretFromEnv = false
	model.InitSessionSecret()
}

// useRestartRedis is one Redis that outlives the restart, with the default
// cache lifetime (60 seconds), so entries cannot expire during the test.
func useRestartRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	previousRedisEnabled, previousRDB := common.RedisEnabled, common.RDB
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RedisEnabled, common.RDB = true, client
	t.Cleanup(func() {
		_ = client.Close()
		common.RedisEnabled, common.RDB = previousRedisEnabled, previousRDB
	})
	return server
}

func sessionCacheKeys(server *miniredis.Miniredis) []string {
	var keys []string
	for _, key := range server.Keys() {
		if strings.HasPrefix(key, "auth:session:") {
			keys = append(keys, key)
		}
	}
	return keys
}

func TestLoginSessionSurvivesARestartOnlyWhileKeepLoginIsOn(t *testing.T) {
	tests := []struct {
		name      string
		keepLogin string // saved before the restart; "" = never saved (on)
		redis     bool
		survives  bool
	}{
		{name: "on without Redis", survives: true},
		{name: "on with Redis", keepLogin: "true", redis: true, survives: true},
		{name: "off", keepLogin: "false", survives: false},
		{name: "off with Redis", keepLogin: "false", redis: true, survives: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			user := setupAuthSessionTestDB(t)
			require.NoError(t, model.DB.AutoMigrate(&model.Option{}, &model.ServerSecret{}))
			previousSessionSecret, previousCryptoSecret := common.SessionSecret, common.CryptoSecret
			previousSource, previousCryptoFromEnv := common.SessionSecretSource, common.CryptoSecretFromEnv
			t.Cleanup(func() {
				common.SessionSecret, common.CryptoSecret = previousSessionSecret, previousCryptoSecret
				common.SessionSecretSource, common.CryptoSecretFromEnv = previousSource, previousCryptoFromEnv
			})
			var server *miniredis.Miniredis
			if tc.redis {
				server = useRestartRedis(t)
			}

			startWithoutSessionSecretEnv(t, "random-at-start-1")
			bundle, err := CreateLoginSession(user.Id, "password", "127.0.0.1", "test-agent")
			require.NoError(t, err)
			identity, err := ParseAccessToken(bundle.AccessToken)
			require.NoError(t, err)
			_, _, err = ValidateLoginSession(identity)
			require.NoError(t, err)
			var cached []string
			var cachedMAC string
			if tc.redis {
				cached = sessionCacheKeys(server)
				require.Len(t, cached, 1)
				cachedMAC = server.HGet(cached[0], "CacheMAC")
				require.NotEmpty(t, cachedMAC)
			}

			if tc.keepLogin != "" {
				require.NoError(t, model.DB.Save(&model.Option{Key: model.KeepLoginAcrossRestartOptionKey, Value: tc.keepLogin}).Error)
			}
			startWithoutSessionSecretEnv(t, "random-at-start-2")

			restored, err := ParseAccessToken(bundle.AccessToken)
			if !tc.survives {
				assert.ErrorIs(t, err, ErrAuthTokenInvalid)
				_, _, err = RefreshLoginSession(bundle.RefreshToken, bundle.Session.SID, "127.0.0.1", "test-agent")
				assert.ErrorIs(t, err, ErrRefreshTokenInvalid)
				stored, err := model.GetUserSessionBySID(bundle.Session.SID)
				require.NoError(t, err)
				assert.Equal(t, model.UserSessionStatusActive, stored.Status, "the restart signs the user out without revoking the session row")
				assert.Zero(t, stored.RevokedAt)
				return
			}
			require.NoError(t, err, "the access token issued before the restart must still verify")
			assert.Equal(t, identity, restored)
			_, cachedUser, err := ValidateLoginSession(restored)
			require.NoError(t, err)
			assert.Equal(t, user.Id, cachedUser.Id)
			if tc.redis {
				// A key or MAC mismatch would miss and write a new entry.
				assert.Equal(t, cached, sessionCacheKeys(server), "the session cache entry written before the restart is used again")
				assert.Equal(t, cachedMAC, server.HGet(cached[0], "CacheMAC"), "its MAC must still verify after the restart")
			}
			refreshed, _, err := RefreshLoginSession(bundle.RefreshToken, bundle.Session.SID, "127.0.0.1", "test-agent")
			require.NoError(t, err, "the refresh cookie issued before the restart must still work")
			assert.Equal(t, bundle.Session.SID, refreshed.Session.SID)
			assert.NotEqual(t, bundle.RefreshToken, refreshed.RefreshToken)
		})
	}
}
