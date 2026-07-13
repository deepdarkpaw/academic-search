// Package ieee implements a typed IEEE Xplore official API adapter.
package ieee

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/httpx"
	"academic-search/internal/venue"
)

// Client is an IEEE Xplore search and article detail adapter.
// The API key is required and is never exposed in Work values or error text.
type Client struct {
	http   *httpx.Client
	apiKey string
}

// New creates an IEEE Xplore client bound to baseURL.
// An empty or whitespace-only apiKey returns CodeInvalidArgument.
func New(baseURL string, httpClient *http.Client, userAgent, apiKey string) (*Client, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "ieee api key is required")
	}
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{
		http:   httpClientX,
		apiKey: key,
	}, nil
}

// Name returns the IEEE provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderIEEE
}

// Search queries IEEE /api/v1/search/articles with provider-neutral filters.
// At most one distinct valid VenueISSN is accepted; application layer fans out
// multi-ISSN searches.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	query := url.Values{}
	query.Set("apikey", c.apiKey)

	if q := strings.TrimSpace(req.Query); q != "" {
		query.Set("querytext", q)
	}
	if author := joinAuthors(req.Authors); author != "" {
		query.Set("author", author)
	}

	issn, err := singleISSN(req.VenueISSNs)
	if err != nil {
		return provider.SearchPage{}, err
	}
	if issn != "" {
		query.Set("issn", issn)
	}
	if req.FromYear > 0 {
		query.Set("start_year", strconv.Itoa(req.FromYear))
	}
	if req.ToYear > 0 {
		query.Set("end_year", strconv.Itoa(req.ToYear))
	}
	if req.OpenAccessOnly {
		query.Set("open_access", "true")
	}

	startRecord, err := parseStartRecord(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}
	maxRecords := clampMaxRecords(req.Limit)
	query.Set("start_record", strconv.Itoa(startRecord))
	query.Set("max_records", strconv.Itoa(maxRecords))

	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, "/api/v1/search/articles", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "ieee search request", err)
	}

	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "ieee search")
	}

	retrievedAt := time.Now().UTC()
	works := make([]domain.Work, 0, len(payload.Articles))
	for _, item := range payload.Articles {
		works = append(works, mapWork(item, retrievedAt))
	}

	nextCursor := ""
	if payload.TotalRecords > 0 {
		nextStart := startRecord + len(payload.Articles)
		if nextStart <= payload.TotalRecords && len(payload.Articles) > 0 {
			nextCursor = strconv.Itoa(nextStart)
		}
	}

	return provider.SearchPage{
		Works:      works,
		NextCursor: nextCursor,
	}, nil
}

// GetByArticleID fetches one work by digits-only IEEE article number.
func (c *Client) GetByArticleID(ctx context.Context, articleID string) (domain.Work, error) {
	id, ok := normalizeArticleID(articleID)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid ieee article id")
	}

	query := url.Values{}
	query.Set("apikey", c.apiKey)
	path := "/api/v1/search/document/" + url.PathEscape(id)
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "ieee detail request", err)
	}

	var payload detailResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return domain.Work{}, mapTransportError(err, "ieee detail")
	}

	item, ok := payload.article()
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "ieee article not found")
	}
	return mapWork(item, time.Now().UTC()), nil
}

func joinAuthors(authors []string) string {
	parts := make([]string, 0, len(authors))
	for _, a := range authors {
		if s := strings.TrimSpace(a); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// singleISSN returns one normalized ISSN or empty. Multiple distinct valid
// ISSNs are rejected so the application can fan out per ISSN.
func singleISSN(rawISSNs []string) (string, error) {
	seen := make(map[string]struct{})
	var first string
	for _, raw := range rawISSNs {
		issn, ok := venue.NormalizeISSN(raw)
		if !ok {
			continue
		}
		if _, exists := seen[issn]; exists {
			continue
		}
		seen[issn] = struct{}{}
		if first == "" {
			first = issn
			continue
		}
		return "", apperr.New(apperr.CodeInvalidArgument, "ieee search accepts at most one venue ISSN")
	}
	return first, nil
}

func parseStartRecord(cursor string) (int, error) {
	s := strings.TrimSpace(cursor)
	if s == "" {
		return 1, nil
	}
	if s != cursor {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid ieee search cursor")
	}
	// Positive decimal only — reject signs, spaces, and non-digits.
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid ieee search cursor")
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid ieee search cursor")
	}
	return n, nil
}

func clampMaxRecords(limit int) int {
	if limit <= 0 {
		return 25
	}
	if limit > 200 {
		return 200
	}
	return limit
}

func normalizeArticleID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	// Reject pure zeros as empty identity while accepting leading zeros otherwise
	// only if the value has at least one non-zero digit; IEEE article numbers are
	// positive digit sequences.
	if strings.TrimLeft(s, "0") == "" {
		return "", false
	}
	return s, true
}

func mapTransportError(err error, op string) error {
	var statusErr *httpx.StatusError
	if errors.As(err, &statusErr) {
		// Never surface raw upstream bodies that may contain secrets; wrap with op only.
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return apperr.New(apperr.CodeNotFound, op)
		case http.StatusTooManyRequests:
			return apperr.New(apperr.CodeRateLimited, op)
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.New(apperr.CodeAuthRequired, op)
		default:
			return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("%s: upstream returned %s", op, statusErr.Status))
		}
	}
	// Transport/decode errors: wrap without embedding request URLs that include apikey.
	return apperr.Wrap(apperr.CodeProviderUnavailable, op, stripAPIKey(err))
}

// stripAPIKey redacts any accidental apikey query fragments from error text.
func stripAPIKey(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if !strings.Contains(strings.ToLower(msg), "apikey=") {
		return err
	}
	return errors.New(redactAPIKey(msg))
}

func redactAPIKey(s string) string {
	const marker = "apikey="
	out := s
	searchFrom := 0
	for {
		relative := strings.Index(strings.ToLower(out[searchFrom:]), marker)
		if relative < 0 {
			return out
		}
		idx := searchFrom + relative
		start := idx + len(marker)
		end := start
		for end < len(out) {
			c := out[end]
			if c == '&' || c == ' ' || c == '"' || c == '\'' || c == ')' || c == '\n' || c == '\r' || c == '\t' {
				break
			}
			end++
		}
		out = out[:start] + "[redacted]" + out[end:]
		searchFrom = start + len("[redacted]")
	}
}
