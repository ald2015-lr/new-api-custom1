package model

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// RegistrationCodeLength is the number of hexadecimal characters of a code.
	RegistrationCodeLength = 6
	// registrationCodeMaxFailures wrong guesses end a code, after which a new
	// one must be requested.
	registrationCodeMaxFailures = 5
)

var registrationCodePattern = regexp.MustCompile(`^[0-9a-f]{6}$`)

// registrationCode is the last code mailed to an address that registers. It is
// the payload of an auth flow found by the address, so that every server of a
// site can check it, also after a restart. The database holds neither the
// address nor the code in clear text.
type registrationCode struct {
	Hash     string `json:"hash"`
	Failures int    `json:"failures"`
}

// SaveRegistrationCode stores the code about to be mailed to email, in place of
// an earlier one. It is valid for common.VerificationValidMinutes.
func SaveRegistrationCode(email, code string) error {
	hash, err := common.Password2Hash(code)
	if err != nil {
		return err
	}
	payload, err := common.Marshal(registrationCode{Hash: hash})
	if err != nil {
		return err
	}
	token, match := registrationCodeFlow(email)
	return DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "token_hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"payload", "created_at", "expires_at", "consumed_at"}),
	}).Create(&AuthFlow{
		TokenHash: authFlowTokenHash(token),
		Purpose:   match.Purpose,
		Payload:   string(payload),
		ExpiresAt: time.Now().Add(time.Duration(common.VerificationValidMinutes) * time.Minute),
	}).Error
}

// CheckRegistrationCode reports whether typed is the unexpired code of email.
// A right code stays as it is, for ConsumeRegistrationCode.
//
// The code is typed or pasted from a mail, so spaces around it and capital
// letters do not matter, and input that cannot be a code is refused without
// counting as a guess. A guess is counted before it is compared, so parallel
// requests on any number of servers never compare more than
// registrationCodeMaxFailures wrong ones.
func CheckRegistrationCode(email, typed string) (bool, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	if !registrationCodePattern.MatchString(typed) {
		return false, nil
	}
	token, match := registrationCodeFlow(email)
	// Another request changed the count between the read and the write.
	for range 4 * registrationCodeMaxFailures {
		flow, code, err := readRegistrationCode(email)
		if err != nil || code == nil {
			return false, err
		}
		code.Failures++
		counted, err := common.Marshal(code)
		if err != nil {
			return false, err
		}
		changed, err := UpdateAuthFlowPayload(token, match, flow.Payload, string(counted))
		if err != nil {
			return false, err
		}
		if !changed {
			continue
		}
		if !common.ValidatePasswordAndHash(typed, code.Hash) {
			return false, nil
		}
		_, err = UpdateAuthFlowPayload(token, match, string(counted), flow.Payload)
		return err == nil, err
	}
	return false, nil
}

// ConsumeRegistrationCode ends the code of email if typed is that code, and
// reports whether it did: of parallel requests one succeeds. A wrong code
// changes nothing and is not counted, so check what a client sent with
// CheckRegistrationCode first.
func ConsumeRegistrationCode(email, typed string) (bool, error) {
	_, code, err := readRegistrationCode(email)
	if err != nil || code == nil || !common.ValidatePasswordAndHash(strings.ToLower(strings.TrimSpace(typed)), code.Hash) {
		return false, err
	}
	token, match := registrationCodeFlow(email)
	_, err = ConsumeAuthFlowWithAction(token, match, func(_ *gorm.DB, flow *AuthFlow) error {
		var current registrationCode
		if err := common.UnmarshalJsonStr(flow.Payload, &current); err != nil {
			return err
		}
		// A newer code may have replaced the one compared above, or wrong
		// guesses may have ended it.
		if current.Hash != code.Hash || current.Failures >= registrationCodeMaxFailures {
			return ErrAuthFlowInvalid
		}
		return nil
	})
	if errors.Is(err, ErrAuthFlowInvalid) || errors.Is(err, ErrAuthFlowExpired) || errors.Is(err, ErrAuthFlowConsumed) {
		return false, nil
	}
	return err == nil, err
}

func registrationCodeFlow(email string) (token string, match AuthFlowMatch) {
	return "registration:" + email, AuthFlowMatch{Purpose: AuthFlowPurposeRegistration}
}

// readRegistrationCode returns the code of email with its flow, or no code when
// there is none, it expired, or it was used or guessed too often.
func readRegistrationCode(email string) (*AuthFlow, *registrationCode, error) {
	flow, err := GetAuthFlow(registrationCodeFlow(email))
	if errors.Is(err, ErrAuthFlowInvalid) || errors.Is(err, ErrAuthFlowExpired) || errors.Is(err, ErrAuthFlowConsumed) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var code registrationCode
	if err := common.UnmarshalJsonStr(flow.Payload, &code); err != nil {
		return nil, nil, err
	}
	if code.Failures >= registrationCodeMaxFailures {
		return nil, nil, nil
	}
	return flow, &code, nil
}
