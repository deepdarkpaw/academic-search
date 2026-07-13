package access

import (
	"net/http"
	"strings"

	"academic-search/internal/apperr"
)

// maxCookieHeaderBytes is the largest Cookie header accepted for application.
const maxCookieHeaderBytes = 64 << 10 // 64 KiB

// ParseCookieHeader parses a browser Cookie request header (name=value pairs).
// Empty headers, oversized payloads, control characters, and malformed pairs are rejected.
// Set-Cookie attributes are not treated as authority metadata; only Cookie pairs are accepted.
func ParseCookieHeader(raw string) ([]*http.Cookie, error) {
	if raw == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header is empty")
	}
	if len(raw) > maxCookieHeaderBytes {
		return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header exceeds 64KB limit")
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header contains forbidden control characters")
	}

	cookies, err := http.ParseCookie(raw)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidArgument, "parse cookie header", err)
	}
	if len(cookies) == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header contains no cookies")
	}
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header contains malformed cookie")
		}
		name := strings.ToLower(c.Name)
		if strings.HasPrefix(name, "$") || isSetCookieAttribute(name) {
			return nil, apperr.New(apperr.CodeInvalidArgument, "cookie header contains Set-Cookie attributes")
		}
	}
	return cookies, nil
}

func isSetCookieAttribute(name string) bool {
	switch name {
	case "path", "domain", "expires", "max-age", "secure", "httponly", "samesite", "partitioned", "priority":
		return true
	default:
		return false
	}
}

// ApplyCookieHeader validates raw as a Cookie header and sets it on req when the request host
// exactly matches allowedHost (case-insensitive, including port) under HTTP(S) without userinfo.
// The Cookie header is set exactly as provided after validation; secrets are never logged.
func ApplyCookieHeader(req *http.Request, raw, allowedHost string) error {
	if req == nil {
		return apperr.New(apperr.CodeInvalidArgument, "request is required")
	}
	if allowedHost == "" {
		return apperr.New(apperr.CodeInvalidArgument, "allowed host is required")
	}
	if req.URL == nil {
		return apperr.New(apperr.CodeInvalidArgument, "request URL is required")
	}

	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return apperr.New(apperr.CodePolicyDenied, "cookie application requires http or https")
	}
	if req.URL.User != nil {
		return apperr.New(apperr.CodePolicyDenied, "cookie application rejects URLs with userinfo")
	}

	host := req.URL.Host
	if host == "" || !strings.EqualFold(host, allowedHost) {
		return apperr.New(apperr.CodePolicyDenied, "request host does not match allowed host")
	}

	if _, err := ParseCookieHeader(raw); err != nil {
		return err
	}

	// Set the Cookie header exactly; do not rewrite or expand attributes.
	req.Header.Set("Cookie", raw)
	return nil
}
