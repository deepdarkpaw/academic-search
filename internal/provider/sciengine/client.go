// Package sciengine implements an experimental IRLA/SciEngine provider.
//
// Documented site-internal endpoints (no credentials/cookies):
//   - POST /SciSearch/searchNew (form-urlencoded)
//   - GET  /restData/initArticle?articleBaseId={baseId}&doi={doi}
//   - GET  /doi/pdf/{articleId} (candidate only; often WAF-challenged)
//
// PDF candidates use /doi/pdf/{recordId|article.id}. Callers must run
// ClassifyPDFResponse because ordinary HTTP often receives Huawei Cloud WAF
// challenge HTML (or HTTP 418) instead of %PDF-.
//
// The misspelled form key jouranlId is intentional and must not be "fixed".
package sciengine

import (
	"bytes"
	"context"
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
)

const (
	maxResponseBytes int64 = 16 << 20
	defaultLimit           = 25
	maxLimit               = 100
	searchPath             = "/SciSearch/searchNew"
	initArticlePath        = "/restData/initArticle"
	// journalBaseID is the documented IRLA journal UUID (misspelled key jouranlId).
	journalBaseID = "451a15a317854f7f970c455fb607664f"
)

// Client is an experimental SciEngine/IRLA search and detail adapter.
// Fields are unexported; construct with New.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates a SciEngine client bound to baseURL.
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

// Name returns the SciEngine provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderSciEngine
}

// Search POSTs form-urlencoded filters to /SciSearch/searchNew.
// Authors and year filters are sent through documented form fields when present.
// OpenAccessOnly is applied as a post-filter on free articleRight access.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	pageNum, err := parseCurrentPage(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}
	pageCount := clampLimit(req.Limit)

	form := buildSearchForm(req, pageNum, pageCount)
	httpReq, err := c.newFormRequest(ctx, searchPath, form)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "sciengine search request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return provider.SearchPage{}, mapTransportError(err, "sciengine search")
	}

	page, total, err := parseSearch(raw, c.baseURL.String(), time.Now().UTC())
	if err != nil {
		return provider.SearchPage{}, err
	}
	page.NextCursor = nextCursor(pageNum, pageCount, total)
	page.Works = postFilterWorks(page.Works, req)
	return page, nil
}

// GetByDOI resolves one DOI via exact search match, then initArticle.
func (c *Client) GetByDOI(ctx context.Context, rawDOI string) (domain.Work, error) {
	doi, ok := domain.NormalizeDOI(rawDOI)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid doi")
	}

	page, err := c.Search(ctx, provider.SearchRequest{
		Query: doi,
		Limit: 25,
	})
	if err != nil {
		return domain.Work{}, err
	}

	baseID := ""
	for _, work := range page.Works {
		if work.DOI == doi {
			if id := strings.TrimSpace(work.ExternalIDs[domain.ProviderSciEngine]); id != "" {
				baseID = id
				break
			}
		}
	}
	if baseID == "" {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "sciengine doi not found")
	}
	return c.GetByRecord(ctx, baseID, doi)
}

// GetByRecord GETs /restData/initArticle for one base identity and DOI.
func (c *Client) GetByRecord(ctx context.Context, recordBaseID, rawDOI string) (domain.Work, error) {
	baseID := strings.TrimSpace(recordBaseID)
	if baseID == "" {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "sciengine record base id is required")
	}
	doi, ok := domain.NormalizeDOI(rawDOI)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid doi")
	}

	query := url.Values{}
	query.Set("articleBaseId", baseID)
	query.Set("doi", doi)
	httpReq, err := c.newGetRequest(ctx, initArticlePath, query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "sciengine init request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return domain.Work{}, mapTransportError(err, "sciengine init")
	}
	return ParseArticle(raw, c.baseURL.String(), time.Now().UTC())
}

func buildSearchForm(req provider.SearchRequest, pageNum, pageCount int) url.Values {
	form := url.Values{}
	// Exact documented key set, including empty values for a stable contract.
	form.Set("queryField_a", strings.TrimSpace(req.Query))
	form.Set("fullnameStr", joinAuthors(req.Authors))
	form.Set("jouranlId", journalBaseID) // intentional misspelling from upstream
	form.Set("bookId", "")
	form.Set("volume", "")
	form.Set("issue", "")
	form.Set("pageNumber", strconv.Itoa(pageNum))
	form.Set("pageCount", strconv.Itoa(pageCount))
	form.Set("curpage", strconv.Itoa(pageNum))
	form.Set("journalTitleFilter", "")
	form.Set("bookTitleStr", "")
	form.Set("fullnameFilter", "")
	form.Set("themeSearch", "")
	form.Set("pubYearFilter", "")
	form.Set("articleTypeFilter", "")
	form.Set("searchType", "commonSearch")
	form.Set("dept", "20")
	form.Set("searchFromYear", yearField(req.FromYear))
	form.Set("searchToYear", yearField(req.ToYear))
	form.Set("pubYearOrder", "")
	form.Set("searchScope", "")
	form.Set("themeFilterStr", "")
	form.Set("resourseCode", "")
	form.Set("resourceType", "")
	form.Set("articleTypeStr", "")
	form.Set("startDate", "")
	form.Set("endDate", "")
	form.Set("keywordStr", "")
	return form
}

func yearField(year int) string {
	if year <= 0 {
		return ""
	}
	return strconv.Itoa(year)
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

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

// parseCurrentPage accepts a positive strict decimal cursor (default 1).
// Whitespace, signs, and non-digit characters are rejected.
func parseCurrentPage(cursor string) (int, error) {
	if cursor == "" {
		return 1, nil
	}
	if strings.TrimSpace(cursor) != cursor {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid sciengine search cursor")
	}
	for _, r := range cursor {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid sciengine search cursor")
		}
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 1 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid sciengine search cursor")
	}
	return n, nil
}

func nextCursor(pageNum, pageCount, total int) string {
	if pageNum < 1 || pageCount < 1 || total < 1 {
		return ""
	}
	if pageNum*pageCount < total {
		return strconv.Itoa(pageNum + 1)
	}
	return ""
}

func (c *Client) newFormRequest(ctx context.Context, path string, form url.Values) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
	body := strings.NewReader(form.Encode())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL.String(), body)
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	if c.userAgent != "" {
		request.Header.Set("User-Agent", c.userAgent)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json, text/plain, */*")
	return request, nil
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
	request.Header.Set("Accept", "application/json, text/plain, */*")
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

	// Huawei Cloud WAF commonly returns 418 with challenge HTML.
	if response.StatusCode == 418 || (looksLikeHTML(body) && htmlx.IsChallengePage(body)) {
		return nil, apperr.New(apperr.CodeBrowserVerificationRequired, "sciengine browser verification required")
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
		case 418:
			return apperr.Wrap(apperr.CodeBrowserVerificationRequired, op, err)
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

// postFilterWorks applies OpenAccessOnly against free_to_read rights.
// Year/author filters are primarily server-side via form fields; OA is local.
func postFilterWorks(works []domain.Work, req provider.SearchRequest) []domain.Work {
	if !req.OpenAccessOnly {
		return works
	}
	out := make([]domain.Work, 0, len(works))
	for _, work := range works {
		if isFreeAccessWork(work) {
			out = append(out, work)
		}
	}
	return out
}

func isFreeAccessWork(work domain.Work) bool {
	for _, rec := range work.ProviderRecords {
		if rec.Rights.Access == domain.AccessFreeToRead || rec.Rights.Access == domain.AccessOpenLicense {
			return true
		}
	}
	for _, cand := range work.FullTextCandidates {
		if cand.Rights.Access == domain.AccessFreeToRead || cand.Rights.Access == domain.AccessOpenLicense {
			return true
		}
	}
	return false
}
