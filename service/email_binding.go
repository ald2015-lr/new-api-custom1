package service

import (
	"crypto/rand"
	"errors"
	"fmt"
	"html"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
)

var (
	ErrAccountEmailInvalid          = errors.New("Please enter a valid email address")
	ErrAccountEmailRestricted       = errors.New("This email address is not allowed by the administrator's email policy.")
	ErrAccountEmailQQNumberRequired = errors.New("QQ mail addresses must use the QQ number, for example 123456789@qq.com.")
	ErrEmailBindingDelivery         = errors.New("Verification email could not be sent. Start email verification again.")
)

var (
	// accountEmailLocalPattern is the RFC 5322 atext set plus the dot. It keeps
	// out quoted local parts, backslashes, spaces and any non-ASCII character
	// (full-width digits, zero-width spaces), each of which would let one
	// mailbox be registered under several "different" addresses.
	accountEmailLocalPattern = regexp.MustCompile("^[a-z0-9!#$%&'*+/=?^_`{|}~.-]+$")
	// accountEmailDomainPattern accepts ASCII letter-digit-hyphen labels only.
	accountEmailDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	// qqNumberPattern is a QQ number: 5 to 11 ASCII digits without a leading 0
	// (the sign-up page checks the same pattern).
	qqNumberPattern = regexp.MustCompile(`^[1-9][0-9]{4,10}$`)
	// qqNumericMailDomains are the QQ Mail domains whose addresses must use
	// the QQ number while EmailQQNumericOnlyEnabled is on. The alias-only
	// domains foxmail.com and vip.qq.com are left out: their addresses are
	// English names, so the rule would only block them.
	qqNumericMailDomains = []string{"qq.com"}
)

type EmailBindingData struct {
	FlowToken           string `json:"flow_token"`
	Email               string `json:"email"`
	CurrentEmail        string `json:"current_email,omitempty"`
	OldEmailRequired    bool   `json:"old_email_required"`
	ExpiresAt           int64  `json:"expires_at"`
	ResendAt            int64  `json:"resend_at"`
	NotificationWarning bool   `json:"notification_warning"`
}

// ValidateAccountEmail is shared by registration mail delivery, registration,
// email binding and OAuth sign-up, so no path that stores an account email can
// bypass the site's address format, domain, QQ number, alias and length rules.
func ValidateAccountEmail(email string) (string, error) {
	// Non-ASCII characters are refused before the address is lowercased:
	// strings.ToLower turns some of them into ASCII letters (the Kelvin sign
	// into k, U+0130 into i), so the stored address would not be the one an
	// OAuth provider vouched for.
	email = strings.TrimSpace(email)
	if strings.ContainsFunc(email, func(r rune) bool { return r > unicode.MaxASCII }) {
		return "", ErrAccountEmailInvalid
	}
	email = model.NormalizeEmail(email)
	if common.Validate.Var(email, "required,email,max=50") != nil {
		return "", ErrAccountEmailInvalid
	}
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return "", ErrAccountEmailInvalid
	}
	if !accountEmailLocalPattern.MatchString(parts[0]) || !accountEmailDomainPattern.MatchString(parts[1]) {
		return "", ErrAccountEmailInvalid
	}
	if common.EmailDomainRestrictionEnabled {
		allowed := slices.Contains(common.EmailDomainWhitelist, parts[1])
		if !allowed {
			return "", ErrAccountEmailRestricted
		}
	}
	// Checked before the alias rule: a numeric QQ address never has an alias
	// character, and this message tells the user what to enter instead.
	if common.EmailQQNumericOnlyEnabled && slices.Contains(qqNumericMailDomains, parts[1]) && !qqNumberPattern.MatchString(parts[0]) {
		return "", ErrAccountEmailQQNumberRequired
	}
	if common.EmailAliasRestrictionEnabled && strings.ContainsAny(parts[0], "+.") {
		return "", ErrAccountEmailRestricted
	}
	return email, nil
}

// AccountEmailRules are the settings that limit which addresses
// ValidateAccountEmail accepts, as a page tells them to somebody who has to
// choose one.
type AccountEmailRules struct {
	Domains  []string `json:"domains,omitempty"`   // the only ones accepted
	QQNumber bool     `json:"qq_number,omitempty"` // qq.com takes the QQ number only
	NoAlias  bool     `json:"no_alias,omitempty"`  // no + and . before the @; not said when only QQ numbers are left
}

// CurrentAccountEmailRules returns nil when no such setting is on.
func CurrentAccountEmailRules() *AccountEmailRules {
	if !common.EmailDomainRestrictionEnabled && !common.EmailQQNumericOnlyEnabled && !common.EmailAliasRestrictionEnabled {
		return nil
	}
	rules := &AccountEmailRules{QQNumber: common.EmailQQNumericOnlyEnabled, NoAlias: common.EmailAliasRestrictionEnabled}
	if common.EmailDomainRestrictionEnabled {
		rules.Domains = slices.DeleteFunc(slices.Clone(common.EmailDomainWhitelist), func(domain string) bool { return strings.TrimSpace(domain) == "" })
		isNumeric := func(domain string) bool { return slices.Contains(qqNumericMailDomains, domain) }
		rules.QQNumber = rules.QQNumber && slices.ContainsFunc(rules.Domains, isNumeric)
		onlyNumbers := rules.QQNumber && !slices.ContainsFunc(rules.Domains, func(domain string) bool { return !isNumeric(domain) })
		rules.NoAlias = rules.NoAlias && !onlyNumbers
	}
	return rules
}

// Why the site would refuse the address that an account has.
const (
	AccountEmailNeedsQQNumber = "qq_number"
	AccountEmailNotAllowed    = "not_allowed"
)

// RefusedAccountEmail returns why the settings of today refuse an address that
// an account already has, or "". Without such a setting every address stays,
// and also with a list of domains that is empty: no other address would do.
func RefusedAccountEmail(email string) string {
	rules := CurrentAccountEmailRules()
	if strings.TrimSpace(email) == "" || rules == nil || common.EmailDomainRestrictionEnabled && len(rules.Domains) == 0 {
		return ""
	}
	_, err := ValidateAccountEmail(email)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrAccountEmailQQNumberRequired):
		return AccountEmailNeedsQQNumber
	default:
		return AccountEmailNotAllowed
	}
}

func StartEmailBinding(identity AuthIdentity, authorization *model.AuthFlowAuthorization, email string, lang string) (*EmailBindingData, error) {
	email, err := ValidateAccountEmail(email)
	if err != nil {
		return nil, err
	}
	context, err := common.Marshal(AccountBindingContext{Provider: "email", Email: email})
	if err != nil {
		return nil, err
	}
	if err := ValidateFlowAuthorization(identity, VerificationOperation{Scope: VerificationScopeAccountBind, Context: context}, authorization); err != nil {
		return nil, err
	}
	user, err := model.GetUserById(identity.UserID, false)
	if err != nil {
		return nil, err
	}
	state := model.EmailBindingState{Authorization: authorization, CurrentEmail: model.NormalizeEmail(user.Email), Email: email, ResendAt: time.Now().Add(model.EmailBindingResendDelay).Unix()}
	requireOld := state.CurrentEmail != "" && authorization.Method != VerificationMethodTwoFA && authorization.Method != VerificationMethodPasskey
	codes, err := generateEmailBindingCodes(requireOld)
	if err != nil {
		return nil, err
	}
	state.NewCodeHash, state.OldCodeHash = codes.NewHash, codes.OldHash
	token, flow, err := model.CreateEmailBinding(identity, state)
	if err != nil {
		return nil, err
	}
	if err := sendEmailBindingCodes(lang, state, codes); err != nil {
		// A partially delivered pair must not leave a usable change request.
		_, _ = model.ConsumeAuthFlow(token, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeEmailBinding, UserId: identity.UserID, SessionId: identity.SessionID})
		return nil, ErrEmailBindingDelivery
	}
	data := emailBindingData(token, flow, &state)
	if state.CurrentEmail != "" && !requireOld {
		data.NotificationWarning = NotifyAccountSecurityChange(lang, state.CurrentEmail, i18n.MsgSecurityEventEmailChangeRequested) != nil
	}
	return data, nil
}

func ResendAccountEmailBinding(identity AuthIdentity, token string, lang string) (*EmailBindingData, error) {
	_, state, err := model.GetEmailBinding(identity, token)
	if err != nil {
		return nil, err
	}
	context, err := common.Marshal(AccountBindingContext{Provider: "email", Email: state.Email})
	if err != nil {
		return nil, err
	}
	if err := ValidateFlowAuthorization(identity, VerificationOperation{Scope: VerificationScopeAccountBind, Context: context}, state.Authorization); err != nil {
		return nil, err
	}
	if state.ResendAt > time.Now().Unix() {
		return nil, model.ErrEmailBindingResendWait
	}
	if state.FailedAttempts >= model.EmailBindingMaxAttempts {
		return nil, model.ErrEmailBindingLocked
	}
	codes, err := generateEmailBindingCodes(state.OldCodeHash != "")
	if err != nil {
		return nil, err
	}
	flow, state, err := model.ResendEmailBinding(identity, token, codes.NewHash, codes.OldHash)
	if err != nil {
		return nil, err
	}
	if err := sendEmailBindingCodes(lang, *state, codes); err != nil {
		_, _ = model.ConsumeAuthFlow(token, model.AuthFlowMatch{Purpose: model.AuthFlowPurposeEmailBinding, UserId: identity.UserID, SessionId: identity.SessionID})
		return nil, ErrEmailBindingDelivery
	}
	return emailBindingData(token, flow, state), nil
}

func FinishEmailBinding(identity AuthIdentity, token, newCode, oldCode string) (*model.EmailBindingState, error) {
	_, state, err := model.GetEmailBinding(identity, token)
	if err != nil {
		return nil, err
	}
	context, err := common.Marshal(AccountBindingContext{Provider: "email", Email: state.Email})
	if err != nil {
		return nil, err
	}
	if err := ValidateFlowAuthorization(identity, VerificationOperation{Scope: VerificationScopeAccountBind, Context: context}, state.Authorization); err != nil {
		return nil, err
	}
	if _, err := ValidateAccountEmail(state.Email); err != nil {
		return nil, err
	}
	return model.CompleteEmailBinding(identity, token, state.Email, newCode, oldCode)
}

type emailBindingCodes struct {
	New, Old         string
	NewHash, OldHash string
}

func generateEmailBindingCodes(requireOld bool) (emailBindingCodes, error) {
	var codes emailBindingCodes
	count := 1
	if requireOld {
		count = 2
	}
	for index := 0; index < count; {
		number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
		if err != nil {
			return codes, err
		}
		code := fmt.Sprintf("%06d", number.Int64())
		if code == codes.New {
			continue
		}
		hash, err := common.Password2Hash(code)
		if err != nil {
			return codes, err
		}
		if index == 0 {
			codes.New, codes.NewHash = code, hash
		} else {
			codes.Old, codes.OldHash = code, hash
		}
		index++
	}
	return codes, nil
}

func sendEmailBindingCodes(lang string, state model.EmailBindingState, codes emailBindingCodes) error {
	subject := i18n.Translate(lang, i18n.MsgEmailBindingSubject, map[string]any{"SystemName": common.SystemName})
	minutes := map[string]any{"Minutes": int(model.EmailBindingTTL / time.Minute)}
	content := fmt.Sprintf("<p>%s</p><p>%s</p><p>%s</p>",
		i18n.Translate(lang, i18n.MsgEmailBindingNewIntro),
		i18n.Translate(lang, i18n.MsgEmailBindingCode, map[string]any{"Code": html.EscapeString(codes.New)}),
		i18n.Translate(lang, i18n.MsgEmailBindingNewValidity, minutes))
	if err := common.SendEmail(subject, state.Email, content); err != nil {
		return err
	}
	if codes.Old != "" {
		content = fmt.Sprintf("<p>%s</p><p>%s</p><p>%s</p>",
			i18n.Translate(lang, i18n.MsgEmailBindingOldIntro),
			i18n.Translate(lang, i18n.MsgEmailBindingCode, map[string]any{"Code": html.EscapeString(codes.Old)}),
			i18n.Translate(lang, i18n.MsgEmailBindingOldValidity, minutes))
		return common.SendEmail(subject, state.CurrentEmail, content)
	}
	return nil
}

func emailBindingData(token string, flow *model.AuthFlow, state *model.EmailBindingState) *EmailBindingData {
	return &EmailBindingData{
		FlowToken: token, Email: state.Email, CurrentEmail: common.MaskEmail(state.CurrentEmail),
		OldEmailRequired: state.OldCodeHash != "", ExpiresAt: flow.ExpiresAt.Unix(), ResendAt: state.ResendAt,
	}
}
