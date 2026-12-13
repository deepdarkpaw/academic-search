package download

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"time"

	"academic-search/internal/apperr"

	"github.com/cenkalti/backoff/v5"
)

// errInterruptedBody marks a mid-stream body interruption eligible for resume/retry.
var errInterruptedBody = errors.New("interrupted response body")

// retriableStatus reports whether an HTTP status may be retried.
func retriableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	default:
		return false
	}
}

// isRetriableError reports whether err should be retried by the transfer loop.
func isRetriableError(err error) bool {
	if err == nil {
		return false
	}
	var permanent *backoff.PermanentError
	if errors.As(err, &permanent) {
		return false
	}
	// Interrupted body is always retriable at the transport layer.
	if errors.Is(err, errInterruptedBody) {
		return true
	}
	code := apperr.CodeOf(err)
	switch code {
	case apperr.CodeRateLimited, apperr.CodeProviderUnavailable, apperr.CodeChangedRemote:
		// changed_remote is retriable because the recovery path is a clean restart.
		return true
	case apperr.CodeAuthRequired, apperr.CodePaywalled, apperr.CodeCaptcha,
		apperr.CodeBrowserVerificationRequired, apperr.CodeNotFound,
		apperr.CodeNotPDF, apperr.CodePolicyDenied, apperr.CodeSyntheticDNS, apperr.CodeUpstreamRejected, apperr.CodeInvalidArgument,
		apperr.CodeCorrupted, apperr.CodeStorage:
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	return false
}

// wrapForRetry converts err into a Permanent error when it must not be retried,
// or a RetryAfterError when the response asks for a delay.
func wrapForRetry(err error, retryAfterHeader string) error {
	if err == nil {
		return nil
	}
	if !isRetriableError(err) {
		return backoff.Permanent(err)
	}
	if seconds := parseRetryAfterSeconds(retryAfterHeader); seconds > 0 {
		// backoff.Retry matches *RetryAfterError via errors.As.
		// Embed the cause so exhausted retries still surface the original code.
		return &retryAfterCause{
			RetryAfterError: backoff.RetryAfterError{Duration: time.Duration(seconds) * time.Second},
			cause:           err,
		}
	}
	return err
}

// retryAfterCause is a *RetryAfterError-compatible delay with an underlying cause.
type retryAfterCause struct {
	backoff.RetryAfterError
	cause error
}

func (e *retryAfterCause) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.RetryAfterError.Error()
}

func (e *retryAfterCause) Unwrap() error { return e.cause }

func (e *retryAfterCause) As(target any) bool {
	retryAfter, ok := target.(**backoff.RetryAfterError)
	if !ok {
		return false
	}
	*retryAfter = &e.RetryAfterError
	return true
}
