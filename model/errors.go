package model

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
)

// Common errors
var (
	ErrDatabase = errors.New("database error")
)

// User auth errors
var (
	ErrInvalidCredentials   = errors.New("invalid credentials")
	ErrUserEmptyCredentials = errors.New("empty credentials")
	ErrLoginUserDisabled    = errors.New("user disabled")
	ErrEmailAlreadyTaken    = errors.New("email already taken")
	// The next two reach the web console, so they carry message keys.
	ErrUsernameTaken     error = common.NewMessage("Username already exists or has been deleted")
	ErrAccountValueTaken error = common.NewMessage("Another account already has one of these values. Please try again.")
	ErrEmailNotFound           = errors.New("email not found")
	ErrEmailAmbiguous          = errors.New("email matches multiple users")
)

// Token auth errors
var (
	ErrTokenNotProvided = errors.New("token not provided")
	ErrTokenInvalid     = errors.New("token invalid")
)

// Redemption errors
var (
	ErrRedeemFailed = errors.New("redeem.failed")
	// ErrRedeemedBefore: the code is in this user's wallet already.
	ErrRedeemedBefore = errors.New("redeem.before")
)

// 2FA errors
var ErrTwoFANotEnabled = errors.New("2fa not enabled")
var ErrTwoFAAlreadyEnabled = errors.New("2fa already enabled")
