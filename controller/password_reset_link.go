package controller

import (
	"cmp"
	"context"
	"errors"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// Codes of the answers to a reset link that cannot be used (HTTP 200,
// success false). The answer depends only on the state of the token the
// client holds, never on whether some address is registered.
const (
	PasswordResetLinkExpiredCode = "PASSWORD_RESET_LINK_EXPIRED"
	PasswordResetLinkUsedCode    = "PASSWORD_RESET_LINK_USED"
	PasswordResetLinkRevokedCode = "PASSWORD_RESET_LINK_REVOKED"
	PasswordResetLinkInvalidCode = "PASSWORD_RESET_LINK_INVALID"
	PasswordResetServerErrorCode = "PASSWORD_RESET_SERVER_ERROR"
)

const (
	passwordResetExpiredMessage = "This password reset link has expired. Please request a new reset email."
	passwordResetUsedMessage    = "This password reset link has already been used, so the password was already reset. If you did not save the new password, request a new reset email."
	passwordResetInvalidMessage = "This password reset link is invalid. Open the link from the reset email again, or copy the whole link into the browser's address bar. If it still fails, request a new reset email."
	passwordResetServerMessage  = "The password could not be reset because of a server error. The link still works: try again in a moment."
	// defaultServerAddress is ServerAddress before an administrator sets it.
	defaultServerAddress = "http://localhost:3000"
	// passwordResetHostLogInterval throttles the ServerAddress mismatch line.
	passwordResetHostLogInterval = 10 * time.Minute
)

// passwordResetRevokedMessages are the texts of PASSWORD_RESET_LINK_REVOKED by
// revoke reason.
var passwordResetRevokedMessages = map[string]string{
	model.PasswordResetRevokedByOtherLink:     "The password was already reset with another reset link, so this link no longer works. If you did not save the new password, request a new reset email.",
	model.PasswordResetRevokedPasswordChanged: "This password reset link no longer works because the account password was changed after it was sent. Request a new reset email if you still need one.",
	model.PasswordResetRevokedSuperseded:      "This password reset link was replaced by newer reset emails. Use the link in one of the newest emails.",
	model.PasswordResetRevokedUndelivered:     "The server could not confirm that this email was sent, so its link was cancelled. Request a new reset email.",
}

// passwordResetHostLoggedAt is the unix time of the last ServerAddress
// mismatch line of this process.
var passwordResetHostLoggedAt atomic.Int64

// passwordResetLinkValidMinutes is the validity of the links mailed now,
// clamped to the accepted range.
func passwordResetLinkValidMinutes() int {
	return min(max(common.PasswordResetLinkValidMinutes, operation_setting.PasswordResetLinkValidMinMinutes), operation_setting.PasswordResetLinkValidMaxMinutes)
}

// sendPasswordResetLink issues a reset link for the account and mails it to
// the address on file; request collects the outcome for the audit row. A
// link that cannot be stored sends no mail; a link whose mail the provider
// did not confirm is revoked.
func sendPasswordResetLink(ctx context.Context, user *model.User, request *passwordResetRequest) {
	request.user, request.outcome = user, "sent"
	minutes := passwordResetLinkValidMinutes()
	token, link, err := model.IssuePasswordResetToken(user, time.Duration(minutes)*time.Minute, time.Now())
	if err != nil {
		request.outcome, request.detail = "send_failed", "store_error"
		return
	}
	request.linkID, request.validMinutes = link.Id, minutes
	common.OptionMapRWMutex.RLock()
	serverAddress, systemName := system_setting.ServerAddress, common.SystemName
	common.OptionMapRWMutex.RUnlock()
	request.linkHost, request.requestHost = passwordResetHostMismatch(ctx, serverAddress, request.host)
	address := strings.TrimRight(serverAddress, "/") + "/user/reset?token=" + token
	subject, content := passwordResetMail(cmp.Or(user.GetSetting().Language, request.lang), systemName, address, minutes)
	// Keep the mailbox spelling on file for delivery, including legacy mixed-case local parts.
	if err := common.SendEmail(subject, strings.TrimSpace(user.Email), content); err != nil {
		// A failed send does not prove the mail was not delivered, but the
		// link of an unconfirmed mail must not stay usable.
		if revokeErr := model.RevokePasswordResetToken(link.Id, model.PasswordResetRevokedUndelivered, time.Now()); revokeErr != nil {
			logger.LogError(ctx, common.LogText("password reset: could not revoke the undelivered link %d", link.Id))
		}
		logger.LogError(ctx, common.LogText("failed to send password reset email to %s: %s", link.Email, err.Error()))
		request.outcome, request.detail = "send_failed", "smtp_error"
	}
}

// passwordResetMail is the subject and HTML body of a reset mail. The
// paragraphs are separated by CRLF so no line of the message comes near the
// 998-octet limit of RFC 5322, beyond which some servers fold a line,
// possibly inside the link.
func passwordResetMail(lang string, siteName string, link string, minutes int) (string, string) {
	systemName := map[string]any{"SystemName": siteName}
	linkParams := map[string]any{"Link": html.EscapeString(link)}
	paragraphs := []string{
		i18n.Translate(lang, i18n.MsgEmailPasswordResetGreeting, systemName),
		i18n.Translate(lang, i18n.MsgEmailPasswordResetLink, linkParams),
		i18n.Translate(lang, i18n.MsgEmailPasswordResetLinkFallback, linkParams) + " ",
		i18n.Translate(lang, i18n.MsgEmailPasswordResetValidity, map[string]any{"Minutes": minutes}),
		i18n.Translate(lang, i18n.MsgEmailPasswordResetSingleUse),
		i18n.Translate(lang, i18n.MsgEmailPasswordResetNextStep),
	}
	return i18n.Translate(lang, i18n.MsgEmailPasswordResetSubject, systemName),
		"<p>" + strings.Join(paragraphs, "</p>\r\n<p>") + "</p>"
}

// passwordResetHostMismatch compares the host of ServerAddress, which the
// links use, with the host this request came to. It returns both when they
// differ: the links then open another site. A site with its own database (a
// ServerAddress copied along with another site's database) does not have the
// token; a site sharing this database does, and the reset happens on its
// domain. Skipped while ServerAddress is unset or the default, and for
// requests to an IP address or localhost (a reverse proxy that does not pass
// the Host header). Only the parsed hostname of the Host header is kept.
func passwordResetHostMismatch(ctx context.Context, serverAddress string, requestHost string) (string, string) {
	if serverAddress == "" || strings.TrimRight(serverAddress, "/") == defaultServerAddress {
		return "", ""
	}
	parsed, err := url.Parse(serverAddress)
	if err != nil {
		return "", ""
	}
	linkHost := strings.ToLower(parsed.Hostname())
	if host, _, err := net.SplitHostPort(requestHost); err == nil {
		requestHost = host
	}
	requestHost = strings.ToLower(strings.Trim(requestHost, "[]"))
	if len(requestHost) > 253 {
		requestHost = requestHost[:253]
	}
	if linkHost == "" || requestHost == "" || requestHost == "localhost" || net.ParseIP(requestHost) != nil || linkHost == requestHost {
		return "", ""
	}
	now := time.Now().Unix()
	last := passwordResetHostLoggedAt.Load()
	if now-last >= int64(passwordResetHostLogInterval/time.Second) && passwordResetHostLoggedAt.CompareAndSwap(last, now) {
		logger.LogWarn(ctx, common.LogText("password reset: links point to %s but this request came to %s; check ServerAddress", linkHost, requestHost))
	}
	return linkHost, requestHost
}

// redeemPasswordResetLink completes a reset through the email link: it
// checks the token (read only), then sets a new password chosen by the
// server in one transaction that also uses up the link, and returns the
// password once. Every request writes one audit row; success also ends the
// login lock of the account and mails a security notice.
func redeemPasswordResetLink(c *gin.Context) {
	var req PasswordResetRequest
	if err := common.DecodeJson(c.Request.Body, &req); err != nil || strings.TrimSpace(req.Token) == "" {
		common.ApiErrorT(c, "Invalid parameters")
		recordPasswordResetAudit(c, nil, "invalid_request", map[string]any{})
		return
	}
	token, cleaned, legacy := model.ParsePasswordResetToken(req.Token)
	if token == "" {
		params := map[string]any{"token_length": utf8.RuneCountInString(req.Token)}
		if legacy {
			// A link mailed before the upgrade: to the user it has expired.
			params["detail"] = "legacy_link"
			writePasswordResetAnswer(c, passwordResetExpiredMessage, gin.H{"code": PasswordResetLinkExpiredCode})
		} else {
			writePasswordResetAnswer(c, passwordResetInvalidMessage, gin.H{"code": PasswordResetLinkInvalidCode})
		}
		recordPasswordResetAudit(c, nil, "malformed", params)
		return
	}
	now := time.Now()
	link, account, refusal, err := model.CheckPasswordResetToken(token, req.Email, now)
	if err != nil {
		writePasswordResetAnswer(c, passwordResetServerMessage, gin.H{"code": PasswordResetServerErrorCode})
		recordPasswordResetAudit(c, nil, "server_error", map[string]any{})
		return
	}
	if refusal != nil {
		refusePasswordResetLink(c, refusal, now, cleaned)
		return
	}
	linkParams := map[string]any{"email": link.Email, "link_id": link.Id}
	// Only a redeemable link costs a password hash (Argon2id by default).
	password := common.GenerateVerificationCode(12)
	passwordHash, err := common.HashAccountPassword(password)
	var user *model.User
	if err == nil {
		user, refusal, err = model.RedeemPasswordResetToken(link, req.Email, passwordHash, now)
	}
	if err != nil {
		if !errors.Is(err, model.ErrPasswordResetStateChanged) {
			logger.LogError(c.Request.Context(), common.LogText("password reset: link %d was not redeemed because of a server error; it still works", link.Id))
		}
		writePasswordResetAnswer(c, passwordResetServerMessage, gin.H{"code": PasswordResetServerErrorCode})
		recordPasswordResetAudit(c, account, "server_error", linkParams)
		return
	}
	if refusal != nil {
		refusePasswordResetLink(c, refusal, now, cleaned)
		return
	}

	// The password has changed: errors from here on are logged and audited,
	// and the answer still carries the password. The auth version moved in
	// the transaction, so old sessions are refused even when these fail.
	var postCommitErrors []string
	if err := model.PublishUserAuthCache(user.Id); err != nil {
		postCommitErrors = append(postCommitErrors, "auth_cache")
		logger.LogError(c.Request.Context(), common.LogText("password reset: could not refresh the cached account of user %d: %s", user.Id, err.Error()))
	}
	if _, err := model.RevokeAllUserSessions(user.Id, "password_reset"); err != nil {
		postCommitErrors = append(postCommitErrors, "sessions")
		logger.LogError(c.Request.Context(), common.LogText("password reset: could not revoke the sessions of user %d: %s", user.Id, err.Error()))
	}
	if err := model.RevokeOtherPasswordResetTokens(user.Id, link.Id, model.PasswordResetRevokedByOtherLink, now); err != nil {
		postCommitErrors = append(postCommitErrors, "other_links")
		logger.LogError(c.Request.Context(), common.LogText("password reset: could not revoke the other reset links of user %d", user.Id))
	}
	// The notice goes out in the background, so a slow mail server never
	// delays the answer that carries the password.
	userId, email, lang := user.Id, strings.TrimSpace(user.Email), service.AccountMailLanguage(c, user.Id)
	gopool.Go(func() {
		if err := service.NotifyAccountSecurityChange(lang, email, i18n.MsgSecurityEventPasswordUpdated); err != nil {
			common.SysError(common.LogText("password reset: could not send the security notice to user %d: %s", userId, err.Error()))
		}
	})
	middleware.ClearLoginLockout(c.Request.Context(), user.Id, user.Username, user.Email)
	// Whoever knew the old password can no longer use up the sign-in codes.
	middleware.ClearLoginEmailLimit(c.Request.Context(), user.Id)
	linkParams["age_seconds"] = now.Unix() - link.CreatedAt
	if cleaned {
		linkParams["cleaned"] = true
	}
	if len(postCommitErrors) > 0 {
		linkParams["post_commit_error"] = strings.Join(postCommitErrors, ", ")
	}
	recordPasswordResetAudit(c, user, "", linkParams)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    password,
		"email":   email,
	})
}

// refusePasswordResetLink answers a link that cannot be used and writes its
// audit row. Rows of a known link carry the address it was mailed to, so the
// console's email filter finds them, and belong to its account; rows of an
// unknown token carry no address and belong to no user.
func refusePasswordResetLink(c *gin.Context, refusal *model.PasswordResetRefusal, now time.Time, cleaned bool) {
	params := map[string]any{}
	var owner *model.User
	link := refusal.Link
	if link != nil {
		params["email"], params["link_id"] = link.Email, link.Id
		owner = refusal.User
		if owner == nil {
			account, err := model.GetUserById(link.UserId, false)
			if err != nil {
				// A deleted account: its role is unknown, so the row stays root-only.
				account = &model.User{Id: link.UserId}
			}
			owner = account
		}
	}
	switch refusal.Reason {
	case model.PasswordResetRefusalExpired:
		params["age_seconds"] = now.Unix() - link.CreatedAt
		params["valid_minutes"] = (link.ExpiresAt - link.CreatedAt) / 60
		writePasswordResetAnswer(c, passwordResetExpiredMessage, gin.H{"code": PasswordResetLinkExpiredCode})
	case model.PasswordResetRefusalUsed:
		params["used_seconds_ago"] = now.Unix() - link.UsedAt
		writePasswordResetAnswer(c, passwordResetUsedMessage, gin.H{"code": PasswordResetLinkUsedCode, "used_at": link.UsedAt})
	case model.PasswordResetRefusalRevoked:
		params["revoke_reason"] = refusal.Detail
		message, ok := passwordResetRevokedMessages[refusal.Detail]
		if !ok {
			message = passwordResetInvalidMessage
		}
		writePasswordResetAnswer(c, message, gin.H{"code": PasswordResetLinkRevokedCode, "revoke_reason": refusal.Detail})
	default: // unknown, mismatch
		if refusal.Detail != "" {
			params["detail"] = refusal.Detail
		}
		writePasswordResetAnswer(c, passwordResetInvalidMessage, gin.H{"code": PasswordResetLinkInvalidCode})
	}
	if cleaned {
		params["cleaned"] = true
	}
	recordPasswordResetAudit(c, owner, refusal.Reason, params)
}

func writePasswordResetAnswer(c *gin.Context, message string, fields gin.H) {
	common.ApiErrorStatus(c, http.StatusOK, common.NewMessage(message), fields)
}
