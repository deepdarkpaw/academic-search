// Package apperr defines stable errors shared across transport and application layers.
package apperr

import "fmt"

// Code is a stable machine-readable failure code.
type Code string

const (
	CodeInvalidArgument             Code = "invalid_argument"
	CodeNotFound                    Code = "not_found"
	CodeAuthRequired                Code = "auth_required"
	CodePaywalled                   Code = "paywalled"
	CodeCaptcha                     Code = "captcha"
	CodeBrowserVerificationRequired Code = "browser_verification_required"
	CodeRateLimited                 Code = "rate_limited"
	CodeNotPDF                      Code = "not_pdf"
	CodeChangedRemote               Code = "changed_remote"
	CodeCorrupted                   Code = "corrupted"
	CodeInterrupted                 Code = "interrupted"
	CodePolicyDenied                Code = "policy_denied"
	CodeSyntheticDNS                Code = "synthetic_dns"
	CodeUpstreamRejected            Code = "upstream_rejected"
	CodeProviderUnavailable         Code = "provider_unavailable"
	CodeStorage                     Code = "storage_error"
	CodeInternal                    Code = "internal_error"
	CodeInvalidCursor               Code = "invalid_cursor"
	CodeCursorResetRequired         Code = "cursor_reset_required"
	CodeQuotaLimited                Code = "quota_limited"
	CodeBudgetExhausted             Code = "budget_exhausted"
	CodeCapped                      Code = "capped"
	CodeUnsupportedFilter           Code = "unsupported_filter"
	CodeAnonymousSearchPaused       Code = "anonymous_search_paused"
)

// Error carries a stable code while preserving the underlying cause.
type Error struct {
	Code    Code
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e.Cause == nil {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
}

func (e *Error) Unwrap() error { return e.Cause }

// New creates an application error without an underlying cause.
func New(code Code, message string) error {
	return &Error{Code: code, Message: message}
}

// Wrap creates an application error that preserves cause.
func Wrap(code Code, message string, cause error) error {
	return &Error{Code: code, Message: message, Cause: cause}
}

// CodeOf returns a stable code for err.
func CodeOf(err error) Code {
	for err != nil {
		if appErr, ok := err.(*Error); ok {
			return appErr.Code
		}
		type unwrapper interface{ Unwrap() error }
		next, ok := err.(unwrapper)
		if !ok {
			break
		}
		err = next.Unwrap()
	}
	return CodeInternal
}
