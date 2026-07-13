// Package cambridge implements a low-speed Cambridge Core / HPLSE HTML adapter.
//
// Documented site-internal endpoints (anonymous HTML only, no WAF handling):
//   - GET /core/journals/high-power-laser-science-and-engineering/listing
//     ?q={query}&searchWithinIds=D30FF81AE5FAEE26735889C8553C99DD&pageNum={n}
//   - GET article landing pages discovered from search results
//
// Venue filters are not sent; the application routes only HPLSE traffic here.
// Challenge pages map to captcha; no CAPTCHA or protection bypass is attempted.
package cambridge

import (
	"bytes"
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
	"academic-search/internal/provider/htmlx"
	"academic-search/internal/provider/httpx"
)

const (
	maxResponseBytes int64 = 8 << 20
	defaultLimit           = 25
	maxLimit               = 100
	listingPath            = "/core/journals/high-power-laser-science-and-engineering/listing"
	// searchWithinIDs is the documented HPLSE product/collection UUID.
	searchWithinIDs = "D30FF81AE5FAEE26735889C8553C99DD"
)

// Client is a low-speed Cambridge Core / HPLSE HTML search and detail adapter.
// Fields are unexported; construct with New.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates a Cambridge Core client bound to baseURL.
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

// Name returns the Cambridge provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderCambridge
}

// Search GETs the HPLSE listing HTML and maps result cards.
// Authors are combined into q when present; venue filters are not sent.
// Year and OA filters are applied conservatively after mapping.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	pageNum, err := parsePageNum(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}
	limit := clampLimit(req.Limit)

	query := buildSearchQuery(req)
	params := url.Values{}
	params.Set("q", query)
	params.Set("searchWithinIds", searchWithinIDs)
	params.Set("pageNum", strconv.Itoa(pageNum))

	httpReq, err := c.newGetRequest(ctx, listingPath, params)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "cambridge search request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return provider.SearchPage{}, mapTransportError(err, "cambridge search")
	}

	page, err := ParseSearch(raw, c.baseURL.String(), time.Now().UTC())
	if err != nil {
		return provider.SearchPage{}, err
	}
	// Fixture HTML has no total; advance when a full page was parsed.
	if len(page.Works) >= limit {
		page.NextCursor = strconv.Itoa(pageNum + 1)
	} else {
		page.NextCursor = ""
	}
	page.Works = postFilterWorks(page.Works, req)
	return page, nil
}

// GetByDOI searches for the DOI, requires an exact normalized match, then
// fetches and parses the matching article landing page.
func (c *Client) GetByDOI(ctx context.Context, rawDOI string) (domain.Work, error) {
	doi, ok := domain.NormalizeDOI(rawDOI)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid doi")
	}

	page, err := c.Search(ctx, provider.SearchRequest{
		Query: doi,
		Limit: defaultLimit,
	})
	if err != nil {
		return domain.Work{}, err
	}

	var sourceURL string
	for _, work := range page.Works {
		if work.DOI == doi {
			if len(work.ProviderRecords) > 0 {
				sourceURL = strings.TrimSpace(work.ProviderRecords[0].SourceURL)
			}
			break
		}
	}
	if sourceURL == "" {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "cambridge doi not found")
	}

	httpReq, err := c.newAbsoluteGetRequest(ctx, sourceURL)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "cambridge detail request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return domain.Work{}, mapTransportError(err, "cambridge detail")
	}

	pageURL := sourceURL
	if httpReq.URL != nil {
		pageURL = httpReq.URL.String()
	}
	return ParseDetail(raw, pageURL, time.Now().UTC())
}

func buildSearchQuery(req provider.SearchRequest) string {
	parts := make([]string, 0, 1+len(req.Authors))
	if q := strings.TrimSpace(req.Query); q != "" {
		parts = append(parts, q)
	}
	for _, author := range req.Authors {
		if a := strings.TrimSpace(author); a != "" {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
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

// parsePageNum accepts a positive strict decimal cursor (default 1).
func parsePageNum(cursor string) (int, error) {
	if cursor == "" {
		return 1, nil
	}
	if strings.TrimSpace(cursor) != cursor {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid cambridge search cursor")
	}
	for _, r := range cursor {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid cambridge search cursor")
		}
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 1 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid cambridge search cursor")
	}
	return n, nil
}

func (c *Client) newGetRequest(ctx context.Context, path string, query url.Values) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
	requestURL.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	if c.userAgent != "" {
		request.Header.Set("User-Agent", c.userAgent)
	}
	request.Header.Set("Accept", "text/html, application/xhtml+xml")
	return request, nil
}

func (c *Client) newAbsoluteGetRequest(ctx context.Context, absolute string) (*http.Request, error) {
	target, err := url.Parse(absolute)
	if err != nil {
		return nil, fmt.Errorf("parse detail URL: %w", err)
	}
	if target.User != nil || target.Scheme != c.baseURL.Scheme || !strings.EqualFold(target.Host, c.baseURL.Host) {
		return nil, apperr.New(apperr.CodePolicyDenied, "cambridge cross-origin detail URL is denied")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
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
		return nil, apperr.New(apperr.CodeCaptcha, "cambridge captcha challenge")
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

func postFilterWorks(works []domain.Work, req provider.SearchRequest) []domain.Work {
	needYear := req.FromYear > 0 || req.ToYear > 0
	needOA := req.OpenAccessOnly
	if !needYear && !needOA {
		return works
	}

	out := make([]domain.Work, 0, len(works))
	for _, work := range works {
		if needYear && !yearMatches(work.Year, req.FromYear, req.ToYear) {
			continue
		}
		if needOA && !isOpenAccessWork(work) {
			continue
		}
		out = append(out, work)
	}
	return out
}

func yearMatches(year, from, to int) bool {
	if year <= 0 {
		return false
	}
	if from > 0 && year < from {
		return false
	}
	if to > 0 && year > to {
		return false
	}
	return true
}

func isOpenAccessWork(work domain.Work) bool {
	for _, rec := range work.ProviderRecords {
		switch rec.Rights.Access {
		case domain.AccessOpenLicense, domain.AccessFreeToRead:
			return true
		}
	}
	for _, cand := range work.FullTextCandidates {
		switch cand.Rights.Access {
		case domain.AccessOpenLicense, domain.AccessFreeToRead:
			return true
		}
	}
	return false
}
