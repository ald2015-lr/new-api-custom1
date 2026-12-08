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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"

	"gorm.io/gorm"
)

// ReferenceGroup is the user group of the channels that serve channel-backed
// references. No user group may use it, and reference channels belong to it
// alone, so audit traffic never reaches a reference.
const ReferenceGroup = "fp_reference"

// maxAuditTokenNameLen bounds the token name as AddToken does.
const maxAuditTokenNameLen = 50

// AuditAccountRequest describes a new audit account.
type AuditAccountRequest struct {
	// Username is trimmed and validated as "Add user" validates it.
	Username string
	// Group is the user group to audit. On rotation the old account's group
	// is kept and this field is ignored.
	Group string
	// TokenGroup is "" (the user's group) or "auto"; DefaultAuditTokenGroup
	// is the default. On rotation the old account's is kept.
	TokenGroup string
	// TokenName is 1 to 50 bytes, as AddToken allows.
	TokenName string
}

// DefaultAuditTokenGroup is the token group of a new audit account whose
// request names none: "auto" when new users' tokens use the auto group, as
// the token sign-up creates, else "" (the user's group).
func DefaultAuditTokenGroup() string {
	if setting.DefaultUseAutoGroup {
		return "auto"
	}
	return ""
}

var (
	// ErrAuditAccountTampered marks a live user or token row of an active
	// audit account that no longer matches what provisioning wrote.
	ErrAuditAccountTampered = errors.New("fingerprint: audit account tampered")
	// ErrAuditAccountKeyUnreadable marks an audit account whose sealed key
	// cannot be opened (the data key changed); the account must be rotated.
	ErrAuditAccountKeyUnreadable = errors.New("fingerprint: audit account key unreadable")
)

// markedMessage is a console message that also matches a sentinel error in
// errors.Is (and its cause, if any), so a caller can both show it and
// classify it.
type markedMessage struct {
	message *common.Message
	mark    error
	cause   error
}

func (m *markedMessage) Error() string { return m.message.Error() }

func (m *markedMessage) Unwrap() []error {
	errs := []error{m.message, m.mark}
	if m.cause != nil {
		errs = append(errs, m.cause)
	}
	return errs
}

// ProvisionAuditAccount creates an audit account: an ordinary user, made as
// "Add user" makes one and moved to req.Group, and one token with the
// defaults of a new token. Nothing tells them apart from accounts root makes
// by hand; only the fp_audit_accounts row marks them, and relay code never
// reads it. The user's password is random and never stored or shown; the
// token key leaves memory only as a sealed copy. Every check (the request,
// the group check, the data key) runs before anything is written.
func ProvisionAuditAccount(ctx context.Context, req AuditAccountRequest) (*model.FpAuditAccount, error) {
	req, err := checkAuditAccountRequest(req)
	if err != nil {
		return nil, err
	}
	user, token, acc, err := newAuditAccountRows(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := model.CreateFpAuditAccount(user, token, acc); err != nil {
		return nil, err
	}
	user.FinishInsert(0)
	return acc, nil
}

// RotateAuditAccount replaces the active account id with a new user and
// token in the same groups, in one transaction, and then revokes the old
// token. The old user is kept, so its logs stay attributable. revokeErr is
// a console message when the new account is live but the old token could
// not be deleted; checking the old account again retries.
func RotateAuditAccount(ctx context.Context, id int64, req AuditAccountRequest) (acc *model.FpAuditAccount, revokeErr error, err error) {
	old, err := activeAuditAccount(id)
	if err != nil {
		return nil, nil, err
	}
	req.Group, req.TokenGroup = old.AccountGroup, old.TokenGroup
	req, err = checkAuditAccountRequest(req)
	if err != nil {
		return nil, nil, err
	}
	user, token, acc, err := newAuditAccountRows(req)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	oldTokenID, oldUserID, err := model.RotateFpAuditAccount(id, user, token, acc, common.GetTimestamp())
	if err != nil {
		return nil, nil, err
	}
	user.FinishInsert(0)
	if err := revokeAuditAccountToken(oldTokenID, oldUserID); err != nil {
		common.SysError(common.LogText("fingerprint audit account %d was rotated to account %d, but its old token %d could not be revoked", id, acc.Id, oldTokenID))
		return acc, common.NewMessage("The old token of audit account {{id}} could not be revoked; check that account again to retry", map[string]any{"id": id}), nil
	}
	return acc, nil, nil
}

// RetireAuditAccount revokes the token of the active account id and then
// retires the account. Revocation comes first: when it fails, nothing
// changes and the error is returned.
func RetireAuditAccount(ctx context.Context, id int64) error {
	acc, err := activeAuditAccount(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := revokeAuditAccountToken(acc.TokenId, acc.UserId); err != nil {
		return err
	}
	_, _, err = model.RetireFpAuditAccount(id, common.GetTimestamp())
	return err
}

// activeAuditAccount reads account id, refusing a missing or retired one.
func activeAuditAccount(id int64) (*model.FpAuditAccount, error) {
	acc, err := model.GetFpAuditAccount(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage("Audit account {{id}} was not found", map[string]any{"id": id})
	}
	if err != nil {
		return nil, err
	}
	if acc.Status != model.FpAuditAccountStatusActive {
		return nil, common.NewMessage("Audit account {{id}} is retired", map[string]any{"id": id})
	}
	return acc, nil
}

// revokeAuditAccountToken soft-deletes a token (with cache invalidation). A
// token that is already gone counts as revoked.
func revokeAuditAccountToken(tokenID, userID int) error {
	err := model.DeleteTokenById(tokenID, userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	return err
}

// checkAuditAccountRequest validates req, trimmed, and its groups.
func checkAuditAccountRequest(req AuditAccountRequest) (AuditAccountRequest, error) {
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || req.Group == "" || req.TokenName == "" || (req.TokenGroup != "" && req.TokenGroup != "auto") {
		return req, common.NewMessage("Invalid parameters")
	}
	if len(req.TokenName) > maxAuditTokenNameLen {
		return req, common.NewMessage("Token name is too long")
	}
	// The password is generated, so only the username and display name are
	// the caller's to validate.
	fields := model.User{Username: req.Username, DisplayName: req.Username}
	if err := common.Validate.StructPartial(&fields, "Username", "DisplayName"); err != nil {
		return req, common.NewMessage("Invalid input {{error}}", map[string]any{"error": err.Error()})
	}
	return req, checkAuditGroups(CurrentDeps(), req.Group, req.TokenGroup)
}

// checkAuditGroups refuses the reference group itself and then applies the
// host's group check; without one, audit accounts are refused.
func checkAuditGroups(d Deps, userGroup, tokenGroup string) error {
	if userGroup == ReferenceGroup {
		return common.NewMessage("Group {{group}} can use the reference group and cannot be audited", map[string]any{"group": userGroup})
	}
	if d.AuditGroupCheck == nil {
		return common.NewMessage("End-to-end audits are not configured")
	}
	return d.AuditGroupCheck(userGroup, tokenGroup)
}

// newAuditAccountRows builds the user, token and account rows of req. The
// key is sealed here, so a missing data key refuses before anything is
// written.
func newAuditAccountRows(req AuditAccountRequest) (*model.User, *model.Token, *model.FpAuditAccount, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, nil, nil, err
	}
	key, err := common.GenerateKey()
	if err != nil {
		return nil, nil, nil, err
	}
	sealed, err := Seal([]byte(key))
	if err != nil {
		return nil, nil, nil, err
	}
	now := common.GetTimestamp()
	user := &model.User{
		Username:    req.Username,
		Password:    base64.StdEncoding.EncodeToString(secret),
		DisplayName: req.Username,
		Role:        common.RoleCommonUser,
		Group:       req.Group,
	}
	token := &model.Token{
		Name:                req.TokenName,
		Key:                 key,
		CreatedTime:         now,
		AccessedTime:        now,
		ExpiredTime:         -1,
		UnlimitedQuota:      true,
		ModelLimitsEnabled:  false,
		Group:               req.TokenGroup,
		CrossGroupRetry:     false,
		AllowUserQuotaQuery: true,
	}
	acc := &model.FpAuditAccount{AccountGroup: req.Group, TokenGroup: req.TokenGroup, TokenKeyEnc: sealed}
	return user, token, acc, nil
}

// openAuditAccountKey opens the sealed token key of acc. A failure is the
// console message that tells root to rotate the account; it matches
// ErrAuditAccountKeyUnreadable and its cause in errors.Is.
func openAuditAccountKey(acc *model.FpAuditAccount) (string, error) {
	key, err := Open(acc.TokenKeyEnc)
	if err != nil || len(key) == 0 {
		return "", &markedMessage{
			message: common.NewMessage("The audit account key cannot be decrypted; rotate the audit account"),
			mark:    ErrAuditAccountKeyUnreadable,
			cause:   err,
		}
	}
	return string(key), nil
}

// CheckAuditAccountRows compares the live users and tokens rows of acc with
// what provisioning wrote and with the opened key. A mismatch returns a
// console message ("Audit account {{id}} no longer matches its user and
// token ({{field}})") that also matches ErrAuditAccountTampered in
// errors.Is; it names the field, never a value. A database error is
// returned as it is: no tamper verdict, the runner retries at the next
// tick. Balance, used quota, request count, remaining quota and access time
// change in normal use and are not compared.
func CheckAuditAccountRows(acc *model.FpAuditAccount, key string) error {
	tampered := func(field string) error {
		return &markedMessage{
			message: common.NewMessage("Audit account {{id}} no longer matches its user and token ({{field}})", map[string]any{
				"id": acc.Id, "field": field,
			}),
			mark: ErrAuditAccountTampered,
		}
	}
	if acc.UserId == 0 {
		return tampered("user")
	}
	user, err := model.GetUserById(acc.UserId, false)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tampered("user")
	}
	if err != nil {
		return err
	}
	switch {
	case user.Status != common.UserStatusEnabled:
		return tampered("user.status")
	case user.Role != common.RoleCommonUser:
		return tampered("user.role")
	case user.Group != acc.AccountGroup:
		return tampered("user.group")
	case user.AuthVersion != acc.UserAuthVersion:
		return tampered("user.auth_version")
	}
	if acc.TokenId == 0 {
		return tampered("token")
	}
	token, err := model.GetTokenById(acc.TokenId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tampered("token")
	}
	if err != nil {
		return err
	}
	switch {
	case token.UserId != acc.UserId:
		return tampered("token.user_id")
	case token.Status != common.TokenStatusEnabled:
		return tampered("token.status")
	case token.Group != acc.TokenGroup:
		return tampered("token.group")
	case token.ExpiredTime != -1:
		return tampered("token.expired_time")
	case !token.UnlimitedQuota:
		return tampered("token.unlimited_quota")
	case token.ModelLimitsEnabled:
		return tampered("token.model_limits_enabled")
	case token.AllowIps != nil && *token.AllowIps != "":
		return tampered("token.allow_ips")
	case token.CrossGroupRetry:
		return tampered("token.cross_group_retry")
	case token.AutoGroups != "":
		return tampered("token.auto_groups")
	}
	live, opened := sha256.Sum256([]byte(token.Key)), sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(live[:], opened[:]) != 1 {
		return tampered("token.key")
	}
	return nil
}

// CheckReferenceChannelGroups refuses unless every channel in channelIDs
// (the channels of a baseline's channel-backed references, discriminators
// included) belongs to exactly one group, ReferenceGroup. Abilities follow
// a channel's group field and are rewritten at every channel save, so
// routing follows it. Together with the group check of audit accounts this
// keeps audit traffic off reference channels.
func CheckReferenceChannelGroups(channelIDs []int) error {
	for _, id := range channelIDs {
		channel, err := model.GetChannelById(id, false)
		if err != nil {
			return err
		}
		if groups := channel.GetGroups(); len(groups) != 1 || groups[0] != ReferenceGroup {
			return common.NewMessage("Reference channel {{id}} must belong only to group {{group}}", map[string]any{
				"id": id, "group": ReferenceGroup,
			})
		}
	}
	return nil
}
