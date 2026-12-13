package model

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// PasswordResetToken is one emailed password reset link. The token itself is
// never stored: TokenHash is the hex SHA-256 of it. A link works once, until
// ExpiresAt, while the account keeps the address and the password it had when
// the link was sent (PasswordFp). Rows are deleted 7 days after they expire,
// including the rows of deleted accounts.
type PasswordResetToken struct {
	Id           int64  `gorm:"primaryKey"`
	TokenHash    string `gorm:"type:char(64);not null;uniqueIndex"`
	UserId       int    `gorm:"not null;index"`
	Email        string `gorm:"type:varchar(255);not null"` // normalised address the link was sent to
	PasswordFp   string `gorm:"type:char(16);not null"`     // first 16 hex of SHA-256(users.password) at issue
	CreatedAt    int64  `gorm:"type:bigint;not null"`
	ExpiresAt    int64  `gorm:"type:bigint;not null;index"`
	UsedAt       int64  `gorm:"type:bigint;not null;default:0"`
	RevokedAt    int64  `gorm:"type:bigint;not null;default:0"`
	RevokeReason string `gorm:"type:varchar(32)"` // one of the PasswordResetRevoked* reasons
}

func (PasswordResetToken) TableName() string {
	return "password_reset_tokens"
}

// Why a link stopped working before it was used or expired.
const (
	PasswordResetRevokedByOtherLink     = "reset_by_other_link" // the password was reset with another link of the account
	PasswordResetRevokedPasswordChanged = "password_changed"    // the password changed after the link was sent
	PasswordResetRevokedSuperseded      = "superseded"          // passwordResetActiveLinksPerAccount newer links work
	PasswordResetRevokedUndelivered     = "undelivered"         // the mail provider did not confirm the mail
)

const (
	// passwordResetActiveLinksPerAccount caps the working links of an account.
	passwordResetActiveLinksPerAccount = 5
	// passwordResetTokenRetentionSeconds keeps rows this long after they expire.
	passwordResetTokenRetentionSeconds = 7 * 24 * 3600
	// passwordResetTokenPrefix names the token format (and keeps a token from
	// ever being parsed as a JSON number).
	passwordResetTokenPrefix              = "pr1"
	passwordResetPasswordFingerprintChars = 16
)

// Why a link cannot be redeemed (PasswordResetRefusal.Reason), and the
// details of a mismatch.
const (
	PasswordResetRefusalUnknown  = "unknown"  // no link has this token
	PasswordResetRefusalUsed     = "used"     // the link was used already
	PasswordResetRefusalRevoked  = "revoked"  // Detail is the revoke reason
	PasswordResetRefusalExpired  = "expired"  // the link is older than its validity
	PasswordResetRefusalMismatch = "mismatch" // Detail is one of the PasswordResetMismatch* values

	PasswordResetMismatchAccountMissing      = "account_missing"       // the account was deleted
	PasswordResetMismatchEmailChanged        = "email_changed"         // the account's address is no longer the one mailed
	PasswordResetMismatchRequestEmailDiffers = "request_email_differs" // the request named another address
)

var (
	passwordResetTokenPattern       = regexp.MustCompile(passwordResetTokenPrefix + `[0-9a-f]{64}`)
	legacyPasswordResetTokenPattern = regexp.MustCompile(`^[0-9a-f]{32}(?:[^0-9a-f]|$)`)

	errPasswordResetClaimLost      = errors.New("password reset link was claimed or changed concurrently")
	errPasswordResetAccountChanged = errors.New("password reset account changed concurrently")
	// ErrPasswordResetStateChanged is returned when a link that could not be
	// claimed reads as redeemable afterwards; the caller answers a server error.
	ErrPasswordResetStateChanged = errors.New("password reset link state changed concurrently")
)

// PasswordResetRefusal says why a reset link cannot be redeemed. Link is nil
// for an unknown token; User is the link's account when it was read.
type PasswordResetRefusal struct {
	Reason string
	Detail string
	Link   *PasswordResetToken
	User   *User
}

// HashPasswordResetToken is the stored form of a token. The token has 256
// random bits, so a plain SHA-256 cannot be inverted and needs no key.
func HashPasswordResetToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// passwordResetPasswordFingerprint binds a link to the password hash the
// account had when the link was sent, so any later password change ends it.
func passwordResetPasswordFingerprint(passwordHash string) string {
	sum := sha256.Sum256([]byte(passwordHash))
	return hex.EncodeToString(sum[:])[:passwordResetPasswordFingerprintChars]
}

// ParsePasswordResetToken finds the token in what a client sent: it removes
// every whitespace character (a link copied across a line break), lowercases
// the rest and takes the first "pr1" + 64 hex characters, so characters an
// autolinker or a copy kept around the token ("'", "。", "&amp;") are ignored.
// cleaned reports that the value was not the bare token. legacy reports a
// 32-hex token of a link mailed before tokens were stored in the database.
func ParsePasswordResetToken(raw string) (token string, cleaned bool, legacy bool) {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, raw)
	if token = passwordResetTokenPattern.FindString(compact); token != "" {
		return token, token != raw, false
	}
	return "", false, legacyPasswordResetTokenPattern.MatchString(compact)
}

// IssuePasswordResetToken stores a new link for the account and returns its
// token. user must carry its stored address and password hash. Earlier links
// keep working; afterwards, best effort, links beyond the newest
// passwordResetActiveLinksPerAccount are revoked as superseded and rows that
// expired more than 7 days ago are deleted. Their errors are only logged: a
// sixth working link is harmless, a reset mail that is not sent is not.
func IssuePasswordResetToken(user *User, validFor time.Duration, now time.Time) (string, *PasswordResetToken, error) {
	if user == nil || user.Id <= 0 {
		return "", nil, errors.New("password reset link needs an account")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", nil, err
	}
	token := passwordResetTokenPrefix + hex.EncodeToString(secret)
	link := &PasswordResetToken{
		TokenHash:  HashPasswordResetToken(token),
		UserId:     user.Id,
		Email:      NormalizeEmail(user.Email),
		PasswordFp: passwordResetPasswordFingerprint(user.Password),
		CreatedAt:  now.Unix(),
		ExpiresAt:  now.Add(validFor).Unix(),
	}
	if err := DB.Create(link).Error; err != nil {
		return "", nil, passwordResetDBError("password reset: could not store a reset link: %s", err)
	}

	var surplus []int64
	err := DB.Model(&PasswordResetToken{}).
		Where("user_id = ? AND used_at = 0 AND revoked_at = 0 AND expires_at > ?", user.Id, now.Unix()).
		Order("created_at desc, id desc").Offset(passwordResetActiveLinksPerAccount).Limit(100).
		Pluck("id", &surplus).Error
	if err == nil && len(surplus) > 0 {
		err = DB.Model(&PasswordResetToken{}).Where("id IN ? AND used_at = 0 AND revoked_at = 0", surplus).
			Updates(map[string]any{"revoked_at": now.Unix(), "revoke_reason": PasswordResetRevokedSuperseded}).Error
	}
	if err != nil {
		common.SysError(common.LogText("password reset: could not revoke the oldest links of user %d: %s", user.Id, sanitizeDBError(err).Error()))
	}
	if err := DB.Where("expires_at < ?", now.Unix()-passwordResetTokenRetentionSeconds).Delete(&PasswordResetToken{}).Error; err != nil {
		common.SysError(common.LogText("password reset: could not delete old reset links: %s", sanitizeDBError(err).Error()))
	}
	return token, link, nil
}

// RevokePasswordResetToken ends a link that is neither used nor revoked.
func RevokePasswordResetToken(id int64, reason string, now time.Time) error {
	return DB.Model(&PasswordResetToken{}).Where("id = ? AND used_at = 0 AND revoked_at = 0", id).
		Updates(map[string]any{"revoked_at": now.Unix(), "revoke_reason": reason}).Error
}

// RevokeOtherPasswordResetTokens ends the account's other working links after
// a successful reset. Correctness does not depend on it (CheckPasswordResetToken
// classifies such links by the password fingerprint); it keeps the table
// truthful for an administrator.
func RevokeOtherPasswordResetTokens(userId int, exceptId int64, reason string, now time.Time) error {
	return DB.Model(&PasswordResetToken{}).
		Where("user_id = ? AND id <> ? AND used_at = 0 AND revoked_at = 0 AND expires_at > ?", userId, exceptId, now.Unix()).
		Updates(map[string]any{"revoked_at": now.Unix(), "revoke_reason": reason}).Error
}

// CheckPasswordResetToken reads the link of a parsed token and its account
// without changing the password (no password hashing happens before a link is
// known to be redeemable). It returns the link and the account when the link
// can be redeemed, a refusal when it cannot, or a database error. A link whose
// account password changed since it was sent is revoked here, with the reason
// reset_by_other_link when another link of the account was used after it was
// sent, else password_changed.
func CheckPasswordResetToken(token string, requestEmail string, now time.Time) (*PasswordResetToken, *User, *PasswordResetRefusal, error) {
	var link PasswordResetToken
	err := DB.Where("token_hash = ?", HashPasswordResetToken(token)).Limit(1).Find(&link).Error
	if err != nil {
		return nil, nil, nil, passwordResetDBError("password reset: could not read a reset link: %s", err)
	}
	if link.Id == 0 {
		return nil, nil, &PasswordResetRefusal{Reason: PasswordResetRefusalUnknown}, nil
	}
	user, refusal, err := classifyPasswordResetToken(&link, requestEmail, now)
	if err != nil {
		return nil, nil, nil, passwordResetDBError("password reset: could not read a reset link: %s", err)
	}
	if refusal != nil {
		return nil, nil, refusal, nil
	}
	return &link, user, nil, nil
}

// classifyPasswordResetToken applies the checks of CheckPasswordResetToken to
// a link read from the database.
func classifyPasswordResetToken(link *PasswordResetToken, requestEmail string, now time.Time) (*User, *PasswordResetRefusal, error) {
	switch {
	case link.UsedAt > 0:
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalUsed, Link: link}, nil
	case link.RevokedAt > 0:
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalRevoked, Detail: link.RevokeReason, Link: link}, nil
	case link.ExpiresAt <= now.Unix():
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalExpired, Link: link}, nil
	}
	var user User
	err := DB.Where("id = ?", link.UserId).Limit(1).Find(&user).Error
	if err != nil {
		return nil, nil, err
	}
	if user.Id == 0 {
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalMismatch, Detail: PasswordResetMismatchAccountMissing, Link: link}, nil
	}
	if detail := passwordResetAccountMismatch(link, &user, requestEmail); detail != "" {
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalMismatch, Detail: detail, Link: link, User: &user}, nil
	}
	if passwordResetPasswordFingerprint(user.Password) == link.PasswordFp {
		return &user, nil, nil
	}
	reason := PasswordResetRevokedPasswordChanged
	var laterResets int64
	err = DB.Model(&PasswordResetToken{}).Where("user_id = ? AND id <> ? AND used_at >= ? AND used_at > 0", link.UserId, link.Id, link.CreatedAt).
		Count(&laterResets).Error
	if err != nil {
		return nil, nil, err
	}
	if laterResets > 0 {
		reason = PasswordResetRevokedByOtherLink
	}
	if err := RevokePasswordResetToken(link.Id, reason, now); err != nil {
		return nil, nil, err
	}
	link.RevokedAt, link.RevokeReason = now.Unix(), reason
	return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalRevoked, Detail: reason, Link: link, User: &user}, nil
}

// passwordResetAccountMismatch returns why a link no longer belongs to the
// account as stored (email_changed), or to the address the request named
// (request_email_differs); "" when it does.
func passwordResetAccountMismatch(link *PasswordResetToken, user *User, requestEmail string) string {
	if NormalizeEmail(user.Email) != link.Email {
		return PasswordResetMismatchEmailChanged
	}
	if requestEmail = NormalizeEmail(requestEmail); requestEmail != "" && requestEmail != link.Email {
		return PasswordResetMismatchRequestEmailDiffers
	}
	return ""
}

// RedeemPasswordResetToken uses a link CheckPasswordResetToken accepted and
// sets the account password to passwordHash, in one transaction whose first
// statement claims the link, so of two concurrent redeems one wins and the
// other is refused as used. The account is locked and checked again; a
// change since the check rolls the claim back and is refused like the check
// would refuse it. Any database error rolls back the claim too, so the link
// keeps working. The account's auth version moves, which ends its sessions;
// publishing the cache and revoking the session rows is the caller's job.
func RedeemPasswordResetToken(link *PasswordResetToken, requestEmail string, passwordHash string, now time.Time) (*User, *PasswordResetRefusal, error) {
	var redeemed User
	err := DB.Transaction(func(tx *gorm.DB) error {
		claim := tx.Model(&PasswordResetToken{}).
			Where("id = ? AND used_at = 0 AND revoked_at = 0 AND expires_at > ?", link.Id, now.Unix()).
			Update("used_at", now.Unix())
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return errPasswordResetClaimLost
		}
		var users []User
		if err := lockForUpdate(tx).Where("id = ?", link.UserId).Limit(1).Find(&users).Error; err != nil {
			return err
		}
		if len(users) == 0 || passwordResetAccountMismatch(link, &users[0], requestEmail) != "" ||
			passwordResetPasswordFingerprint(users[0].Password) != link.PasswordFp {
			return errPasswordResetAccountChanged
		}
		redeemed = users[0]
		if _, err := IncrementUserAuthVersionWithTx(tx, redeemed.Id); err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", redeemed.Id).Update("password", passwordHash).Error
	})
	if err == nil {
		redeemed.Password = passwordHash
		link.UsedAt = now.Unix()
		return &redeemed, nil, nil
	}
	if !errors.Is(err, errPasswordResetClaimLost) && !errors.Is(err, errPasswordResetAccountChanged) {
		return nil, nil, passwordResetDBError("password reset: could not redeem a reset link, the link still works: %s", err)
	}
	// Classify with a fresh read after the transaction: what a plain read
	// inside it sees of a concurrent commit depends on the database.
	var fresh PasswordResetToken
	if err := DB.Where("id = ?", link.Id).Limit(1).Find(&fresh).Error; err != nil {
		return nil, nil, passwordResetDBError("password reset: could not read a reset link: %s", err)
	}
	if fresh.Id == 0 {
		return nil, &PasswordResetRefusal{Reason: PasswordResetRefusalUnknown}, nil
	}
	_, refusal, err := classifyPasswordResetToken(&fresh, requestEmail, now)
	if err != nil {
		return nil, nil, passwordResetDBError("password reset: could not read a reset link: %s", err)
	}
	if refusal != nil {
		return nil, refusal, nil
	}
	return nil, nil, ErrPasswordResetStateChanged
}

// passwordResetDBError logs a database error of the reset link flow with the
// line format (one %s), without the driver's message, which may quote
// values, and returns the error.
func passwordResetDBError(format string, err error) error {
	common.SysError(common.LogText(format, sanitizeDBError(err).Error()))
	return err
}
