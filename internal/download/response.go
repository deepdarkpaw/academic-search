package download

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/provider/htmlx"
)

// isStrongETag accepts the quoted opaque-tag syntax from RFC 9110 §8.8.3.
// A weak validator or arbitrary text is never suitable for If-Range.
func isStrongETag(etag string) bool {
	etag = strings.TrimSpace(etag)
	if len(etag) < 2 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return false
	}
	for i := 1; i < len(etag)-1; i++ {
		if b := etag[i]; b < 0x21 || b == '"' || b == 0x7f {
			return false
		}
	}
	return true
}

// parseContentRange parses a Content-Range header of the form:
//
//	bytes start-end/total
//	bytes */total
func parseContentRange(header string) (start, end, total int64, star bool, err error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, 0, 0, false, fmt.Errorf("empty Content-Range")
	}
	if !strings.HasPrefix(strings.ToLower(header), "bytes ") {
		return 0, 0, 0, false, fmt.Errorf("Content-Range must use bytes unit")
	}
	spec := strings.TrimSpace(header[len("bytes "):])
	parts := strings.Split(spec, "/")
	if len(parts) != 2 {
		return 0, 0, 0, false, fmt.Errorf("invalid Content-Range format")
	}
	totalPart := strings.TrimSpace(parts[1])
	if totalPart == "*" {
		total = -1
	} else {
		total, err = strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total < 0 {
			return 0, 0, 0, false, fmt.Errorf("invalid Content-Range total")
		}
	}
	rangePart := strings.TrimSpace(parts[0])
	if rangePart == "*" {
		return 0, 0, total, true, nil
	}
	se := strings.Split(rangePart, "-")
	if len(se) != 2 {
		return 0, 0, 0, false, fmt.Errorf("invalid Content-Range range")
	}
	start, err = strconv.ParseInt(strings.TrimSpace(se[0]), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false, fmt.Errorf("invalid Content-Range start")
	}
	end, err = strconv.ParseInt(strings.TrimSpace(se[1]), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false, fmt.Errorf("invalid Content-Range end")
	}
	return start, end, total, false, nil
}

// parseRetryAfterSeconds converts a Retry-After header into whole seconds.
// Returns 0 when the header is absent or unparsable.
func parseRetryAfterSeconds(header string) int {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(header); err == nil {
		if seconds < 0 {
			return 0
		}
		return seconds
	}
	if t, err := http.ParseTime(header); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		sec := int(d.Round(time.Second) / time.Second)
		if sec < 1 {
			return 1
		}
		return sec
	}
	return 0
}

// classifyHTTPError maps non-success statuses and body markers to stable codes.
func classifyHTTPError(status int, contentType string, peek []byte) error {
	lowerType := strings.ToLower(contentType)
	bodyLower := strings.ToLower(string(peek))

	switch status {
	case http.StatusUnauthorized:
		return apperr.New(apperr.CodeAuthRequired, "upstream requires authentication")
	case http.StatusPaymentRequired:
		return apperr.New(apperr.CodePaywalled, "upstream reports payment required")
	case http.StatusForbidden:
		if looksLikeCaptcha(bodyLower) {
			return apperr.New(apperr.CodeCaptcha, "upstream returned a captcha challenge")
		}
		if looksLikeBrowserVerification(bodyLower) || htmlx.IsChallengePage(peek) {
			return apperr.New(apperr.CodeBrowserVerificationRequired, "upstream requires browser verification")
		}
		if looksLikePaywall(bodyLower) {
			return apperr.New(apperr.CodePaywalled, "upstream denied access as paywalled")
		}
		return apperr.New(apperr.CodeAuthRequired, "upstream forbidden the request")
	case http.StatusNotAcceptable:
		return apperr.New(apperr.CodeUpstreamRejected, "upstream did not accept the PDF request (HTTP 406)")
	case http.StatusNotFound:
		return apperr.New(apperr.CodeNotFound, "upstream resource not found")
	case http.StatusTooManyRequests:
		return apperr.New(apperr.CodeRateLimited, "upstream rate limited the request")
	case http.StatusRequestTimeout:
		return apperr.New(apperr.CodeProviderUnavailable, "upstream request timed out")
	}

	if status == http.StatusOK || status == http.StatusPartialContent {
		// Continue classification of body shape below for success statuses.
	} else if status >= 500 && status <= 599 {
		return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("upstream returned %d", status))
	} else if status >= 400 {
		return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("upstream returned %d", status))
	}

	if strings.Contains(lowerType, "text/html") || looksLikeHTML(peek) {
		if looksLikeCaptcha(bodyLower) {
			return apperr.New(apperr.CodeCaptcha, "upstream returned captcha HTML")
		}
		if looksLikeBrowserVerification(bodyLower) || htmlx.IsChallengePage(peek) {
			return apperr.New(apperr.CodeBrowserVerificationRequired, "upstream returned browser verification HTML")
		}
		if looksLikeLogin(bodyLower) {
			return apperr.New(apperr.CodeAuthRequired, "upstream returned a login page")
		}
		if looksLikePaywall(bodyLower) {
			return apperr.New(apperr.CodePaywalled, "upstream returned a paywall page")
		}
		return apperr.New(apperr.CodeNotPDF, "upstream returned HTML instead of PDF")
	}
	return nil
}

func looksLikeHTML(data []byte) bool {
	trimmed := bytes.TrimLeftFunc(data, unicode.IsSpace)
	if len(trimmed) == 0 {
		return false
	}
	lower := bytes.ToLower(trimmed)
	return bytes.HasPrefix(lower, []byte("<!doctype html")) ||
		bytes.HasPrefix(lower, []byte("<html")) ||
		bytes.Contains(lower, []byte("<html"))
}

func looksLikeLogin(body string) bool {
	markers := []string{
		"sign in", "log in", "login", "username", "password",
		"shibboleth", "sso", "authenticate",
	}
	for _, m := range markers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

func looksLikeCaptcha(body string) bool {
	markers := []string{"captcha", "recaptcha", "hcaptcha", "验证码"}
	for _, m := range markers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

func looksLikeBrowserVerification(body string) bool {
	markers := []string{
		"access verification", "security verification", "bot-manager-challenge",
		"browser verification", "cf-browser-verification", "just a moment",
		"enable javascript", "checking your browser",
	}
	for _, m := range markers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

func looksLikePaywall(body string) bool {
	markers := []string{
		"purchase", "subscribe", "subscription required", "buy this article",
		"paywall", "institutional access", "get access",
	}
	for _, m := range markers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

// hasPDFMagic reports whether data starts with %PDF- after leading whitespace.
func hasPDFMagic(data []byte) bool {
	trimmed := bytes.TrimLeftFunc(data, unicode.IsSpace)
	return bytes.HasPrefix(trimmed, []byte("%PDF-"))
}

// hasEOFMarker reports whether the last 4KiB of data contains %%EOF.
func hasEOFMarker(data []byte) bool {
	const window = 4096
	if len(data) == 0 {
		return false
	}
	start := 0
	if len(data) > window {
		start = len(data) - window
	}
	return bytes.Contains(data[start:], []byte("%%EOF"))
}

func hasEOFMarkerFile(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeStorage, "open PDF for EOF validation", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, apperr.Wrap(apperr.CodeStorage, "stat PDF for EOF validation", err)
	}
	if info.Size() == 0 {
		return false, nil
	}
	const window int64 = 4096
	start := info.Size() - window
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	n, err := file.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, apperr.Wrap(apperr.CodeStorage, "read PDF EOF window", err)
	}
	return bytes.Contains(buf[:n], []byte("%%EOF")), nil
}
