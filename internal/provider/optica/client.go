// Package optica implements an experimental Optica Publishing Group search adapter.
//
// The /search_wrapper.cfm endpoint is an undocumented site-internal JSON API.
// Request envelope assumptions (unofficial, derived from browser inspection):
//   - POST body is a typed JSON map: map._children.entry[] with string key/value pairs
//   - Core keys: query-text, start-value, num-results, sort-by=date
//   - Optional: journal, search-in-journals, authors, years-between (from-to)
//
// PDF candidates point at viewmedia.cfm; callers must run ClassifyPDFResponse
// because ordinary HTTP often receives Radware CAPTCHA HTML instead of %PDF-.
package optica

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/htmlx"
	"academic-search/internal/provider/httpx"
	"academic-search/internal/venue"
)

const (
	maxResponseBytes int64 = 16 << 20
	defaultLimit           = 25
	maxLimit               = 100
	searchPath             = "/search_wrapper.cfm"
)

// Client is an experimental Optica search adapter.
// Fields are unexported; construct with New.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates an Optica client bound to baseURL.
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

// Name returns the Optica provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderOptica
}

// Search POSTs provider-neutral filters to /search_wrapper.cfm.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	start, err := parseStart(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}
	journalCode, err := resolveJournalCode(req.VenueISSNs)
	if err != nil {
		return provider.SearchPage{}, err
	}

	body, err := buildSearchEnvelope(req, start, journalCode)
	if err != nil {
		return provider.SearchPage{}, err
	}

	httpReq, err := c.newJSONRequest(ctx, searchPath, body)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "optica search request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return provider.SearchPage{}, mapTransportError(err, "optica search")
	}

	return ParseSearch(raw, c.baseURL.String(), time.Now().UTC())
}

func (c *Client) newJSONRequest(ctx context.Context, path string, body []byte) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	if c.userAgent != "" {
		request.Header.Set("User-Agent", c.userAgent)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	return request, nil
}

func (c *Client) doBounded(request *http.Request) ([]byte, error) {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send provider request: %w", err)
	}
	defer response.Body.Close()

	reader := io.LimitReader(response.Body, maxResponseBytes+1)
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read provider response: %w", err)
	}
	if int64(len(body)) > maxResponseBytes {
		return nil, fmt.Errorf("decode provider response: response exceeds %d bytes", maxResponseBytes)
	}

	// 202 Accepted is still a 2xx code but Optica uses it for CAPTCHA challenges.
	if response.StatusCode == http.StatusAccepted {
		return nil, apperr.New(apperr.CodeCaptcha, "optica captcha challenge")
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

	// Successful status with HTML (challenge already handled) is not a search payload.
	if looksLikeHTML(body) {
		if htmlx.IsChallengePage(body) {
			return nil, apperr.New(apperr.CodeCaptcha, "optica captcha challenge")
		}
		return nil, apperr.New(apperr.CodeProviderUnavailable, "optica returned HTML instead of search JSON")
	}
	return body, nil
}

// searchEnvelope is the unofficial Optica search request shape.
// Observed form: {"map":{"_children":{"entry":[{"key":"...","value":"..."}, ...]}}}
type searchEnvelope struct {
	Map searchMap `json:"map"`
}

type searchMap struct {
	Children searchChildren `json:"_children"`
}

type searchChildren struct {
	Entry []searchEntry `json:"entry"`
}

type searchEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func buildSearchEnvelope(req provider.SearchRequest, start int, journalCode string) ([]byte, error) {
	entries := []searchEntry{
		{Key: "query-text", Value: strings.TrimSpace(req.Query)},
		{Key: "start-value", Value: strconv.Itoa(start)},
		{Key: "num-results", Value: strconv.Itoa(clampLimit(req.Limit))},
		{Key: "sort-by", Value: "date"},
	}
	if journalCode != "" {
		entries = append(entries,
			searchEntry{Key: "journal", Value: journalCode},
			searchEntry{Key: "search-in-journals", Value: journalCode},
		)
	}
	if authors := joinAuthors(req.Authors); authors != "" {
		entries = append(entries, searchEntry{Key: "authors", Value: authors})
	}
	if years := yearsBetween(req.FromYear, req.ToYear); years != "" {
		entries = append(entries, searchEntry{Key: "years-between", Value: years})
	}

	payload := searchEnvelope{
		Map: searchMap{
			Children: searchChildren{Entry: entries},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "marshal optica search request", err)
	}
	return data, nil
}

func joinAuthors(authors []string) string {
	parts := make([]string, 0, len(authors))
	for _, author := range authors {
		if s := strings.TrimSpace(author); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "; ")
}

func yearsBetween(fromYear, toYear int) string {
	if fromYear <= 0 && toYear <= 0 {
		return ""
	}
	from := "0"
	to := "9999"
	if fromYear > 0 {
		from = strconv.Itoa(fromYear)
	}
	if toYear > 0 {
		to = strconv.Itoa(toYear)
	}
	return from + "-" + to
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

// parseStart accepts a non-negative strict decimal cursor (default 0).
// Whitespace, signs, and non-digit characters are rejected.
func parseStart(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	if strings.TrimSpace(cursor) != cursor {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid optica search cursor")
	}
	for _, r := range cursor {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid optica search cursor")
		}
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid optica search cursor")
	}
	return n, nil
}

// resolveJournalCode maps VenueISSNs onto at most one Optica journal code.
// Multiple distinct codes are rejected so the application can fan out.
func resolveJournalCode(rawISSNs []string) (string, error) {
	seen := make(map[string]struct{})
	var first string
	for _, raw := range rawISSNs {
		issn, ok := venue.NormalizeISSN(raw)
		if !ok {
			return "", apperr.New(apperr.CodeInvalidArgument, "invalid Optica journal ISSN")
		}
		code, ok := journalCodeForISSN(issn)
		if !ok {
			return "", apperr.New(apperr.CodeInvalidArgument, "unsupported Optica journal ISSN")
		}
		if _, exists := seen[code]; exists {
			continue
		}
		seen[code] = struct{}{}
		if first == "" {
			first = code
			continue
		}
		return "", apperr.New(apperr.CodeInvalidArgument, "optica search accepts at most one journal code")
	}
	return first, nil
}

func mapTransportError(err error, op string) error {
	if apperr.CodeOf(err) != apperr.CodeInternal {
		// Preserve stable codes already produced (captcha, etc.).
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
