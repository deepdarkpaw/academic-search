// Package opticsjournal implements a default-off opticsjournal.net detail/PDF parser.
//
// Ordinary HTTP frequently hits Alibaba Cloud WAF. This package never attempts
// challenge solving; challenge HTML maps to browser_verification_required.
//
// Only relative paths or same-host absolute URLs under the configured base are
// accepted by GetByPath (SSRF protection).
package opticsjournal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider/htmlx"
	"academic-search/internal/provider/httpx"
)

const maxResponseBytes int64 = 8 << 20

// Client is a default-off opticsjournal detail adapter.
// Fields are unexported; construct with New.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates an opticsjournal client bound to baseURL.
// A nil httpClient uses http.DefaultClient.
func New(baseURL string, httpClient *http.Client, userAgent string) (*Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse provider base URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("provider base URL must use http or https")
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("provider base URL requires a host")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		baseURL:    parsed,
		httpClient: httpClient,
		userAgent:  strings.TrimSpace(userAgent),
	}, nil
}

// Name returns the opticsjournal provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderOpticsJournal
}

// GetByPath fetches one HTML detail page for a relative path or same-host URL.
// Cross-host absolute URLs and non-HTTP(S) schemes are rejected as policy_denied.
func (c *Client) GetByPath(ctx context.Context, path string) (domain.Work, error) {
	target, err := c.resolveSafeURL(path)
	if err != nil {
		return domain.Work{}, err
	}

	httpReq, err := c.newGetRequest(ctx, target)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "opticsjournal detail request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return domain.Work{}, mapTransportError(err, "opticsjournal detail")
	}

	pageURL := target
	if httpReq.URL != nil {
		pageURL = httpReq.URL.String()
	}
	return ParseDetail(raw, pageURL, time.Now().UTC())
}

func (c *Client) resolveSafeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", apperr.New(apperr.CodeInvalidArgument, "opticsjournal path is required")
	}

	// Relative path (including root-relative).
	if !strings.Contains(raw, "://") {
		if strings.HasPrefix(raw, "//") {
			return "", apperr.New(apperr.CodePolicyDenied, "opticsjournal scheme-relative URLs are denied")
		}
		ref, err := url.Parse(raw)
		if err != nil {
			return "", apperr.New(apperr.CodeInvalidArgument, "invalid opticsjournal path")
		}
		resolved := c.baseURL.ResolveReference(ref)
		if !sameHost(c.baseURL, resolved) {
			return "", apperr.New(apperr.CodePolicyDenied, "opticsjournal path resolved off configured host")
		}
		if resolved.Scheme != "http" && resolved.Scheme != "https" {
			return "", apperr.New(apperr.CodePolicyDenied, "opticsjournal URL scheme is denied")
		}
		return resolved.String(), nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", apperr.New(apperr.CodeInvalidArgument, "invalid opticsjournal URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", apperr.New(apperr.CodePolicyDenied, "opticsjournal URL scheme is denied")
	}
	if !sameHost(c.baseURL, parsed) {
		return "", apperr.New(apperr.CodePolicyDenied, "opticsjournal cross-host URL is denied")
	}
	return parsed.String(), nil
}

func sameHost(base, candidate *url.URL) bool {
	if base == nil || candidate == nil {
		return false
	}
	return base.User == nil && candidate.User == nil &&
		strings.EqualFold(base.Scheme, candidate.Scheme) &&
		strings.EqualFold(base.Host, candidate.Host)
}

func (c *Client) newGetRequest(ctx context.Context, absolute string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, absolute, nil)
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	if c.userAgent != "" {
		request.Header.Set("User-Agent", c.userAgent)
	}
	request.Header.Set("Accept", "text/html, application/xhtml+xml")
	return request, nil
}

func (c *Client) doBounded(request *http.Request) ([]byte, error) {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send provider request: %w", err)
	}
	defer response.Body.Close()

	body, err := htmlx.ReadBounded(response.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("read provider response: %w", err)
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > 4096 {
			snippet = snippet[:4096]
		}
		return nil, &httpx.StatusError{
			StatusCode: response.StatusCode,
			Status:     response.Status,
			RetryAfter: response.Header.Get("Retry-After"),
			Body:       strings.TrimSpace(snippet),
		}
	}

	if looksLikeHTML(body) && htmlx.IsChallengePage(body) {
		return nil, apperr.New(apperr.CodeBrowserVerificationRequired, "opticsjournal waf challenge")
	}
	return body, nil
}

func mapTransportError(err error, op string) error {
	if apperr.CodeOf(err) != apperr.CodeInternal {
		var appErr *apperr.Error
		if errors.As(err, &appErr) {
			return err
		}
	}
	var statusErr *httpx.StatusError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return apperr.Wrap(apperr.CodeNotFound, op, err)
		case http.StatusTooManyRequests:
			return apperr.Wrap(apperr.CodeRateLimited, op, err)
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.Wrap(apperr.CodeAuthRequired, op, err)
		default:
			return apperr.Wrap(apperr.CodeProviderUnavailable, op, err)
		}
	}
	return apperr.Wrap(apperr.CodeProviderUnavailable, op, err)
}

func looksLikeHTML(data []byte) bool {
	trim := bytes.TrimSpace(data)
	if len(trim) == 0 {
		return false
	}
	lower := bytes.ToLower(trim)
	return bytes.HasPrefix(lower, []byte("<!doctype html")) ||
		bytes.HasPrefix(lower, []byte("<html")) ||
		bytes.Contains(lower[:min(len(lower), 256)], []byte("<html"))
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
