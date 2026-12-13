// Package hplpb implements a stable anonymous HPLPB (强激光与粒子束) provider.
//
// Documented site-internal endpoints (no credentials/cookies):
//   - POST /data/search/searchResult (form-urlencoded JSON body, often text/plain)
//   - GET  /cn/article/doi/{doi}
//   - POST /article/checkArticlePdf?id={articleId}
//
// Official PDF preview candidates use /cn/article/pdf/preview/{doi}.pdf.
package hplpb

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
	searchPath             = "/data/search/searchResult"
	detailPathPrefix       = "/cn/article/doi/"
	checkPDFPath           = "/article/checkArticlePdf"
	// journalID is the documented HPLPB journal UUID on the search form.
	journalID = "ff007540-a7c7-4752-b593-efa08309babb"
)

// Client is an anonymous HPLPB search/detail/PDF-access adapter.
// Fields are unexported; construct with New.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates an HPLPB client bound to baseURL.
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

// Name returns the HPLPB provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderHPLPB
}

// Search POSTs form-urlencoded filters to /data/search/searchResult.
// Authors with a non-empty query are not combined into unsupported syntax;
// year/author/OA filters are applied conservatively on the mapped page.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	pageNum, err := parseCurrentPage(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}

	form := buildSearchForm(req, pageNum)
	httpReq, err := c.newFormRequest(ctx, searchPath, form, "")
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb search request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return provider.SearchPage{}, mapTransportError(err, "hplpb search")
	}

	page, err := ParseSearch(raw, c.baseURL.String(), time.Now().UTC())
	if err != nil {
		return provider.SearchPage{}, err
	}
	page.Works = postFilterWorks(page.Works, req)
	return page, nil
}

// GetByDOI fetches one article HTML detail page by normalized DOI.
func (c *Client) GetByDOI(ctx context.Context, rawDOI string) (domain.Work, error) {
	doi, ok := domain.NormalizeDOI(rawDOI)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid doi")
	}

	// The DOI itself is case-insensitive, but the journal's article route
	// recognizes the registered HPLPB prefix only in uppercase.
	siteDOI := doi
	registrant, suffix, _ := strings.Cut(doi, "/")
	if rest, ok := strings.CutPrefix(suffix, "hplpb"); ok {
		siteDOI = registrant + "/HPLPB" + rest
	}
	path := detailPathPrefix + url.PathEscape(siteDOI)
	httpReq, err := c.newGetRequest(ctx, path)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb detail request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return domain.Work{}, mapTransportError(err, "hplpb detail")
	}

	pageURL := c.baseURL.ResolveReference(&url.URL{Path: path}).String()
	// Prefer the actual request URL when available.
	if httpReq.URL != nil {
		pageURL = httpReq.URL.String()
	}
	return ParseDetail(raw, pageURL, time.Now().UTC())
}

// CheckPDFAccess POSTs /article/checkArticlePdf?id={articleID} and reports access.
// When allowed and a valid DOI is present, doi is the normalized form.
func (c *Client) CheckPDFAccess(ctx context.Context, articleID string) (bool, string, error) {
	id := strings.TrimSpace(articleID)
	if id == "" {
		return false, "", apperr.New(apperr.CodeInvalidArgument, "hplpb article id is required")
	}

	// Query carries the id; body is empty form-urlencoded for Content-Type consistency.
	query := "id=" + url.QueryEscape(id)
	httpReq, err := c.newFormRequest(ctx, checkPDFPath, url.Values{}, query)
	if err != nil {
		return false, "", apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb check pdf request", err)
	}

	raw, err := c.doBounded(httpReq)
	if err != nil {
		return false, "", mapTransportError(err, "hplpb check pdf")
	}

	var payload checkPDFResponse
	if err := decodeStrictJSON(raw, &payload); err != nil {
		return false, "", apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb check pdf decode", err)
	}

	allowed := bool(payload.Access) || bool(payload.Result)
	doi := ""
	if normalized, ok := domain.NormalizeDOI(payload.DOI); ok {
		doi = normalized
	}
	return allowed, doi, nil
}

func buildSearchForm(req provider.SearchRequest, pageNum int) url.Values {
	query := strings.TrimSpace(req.Query)
	searchField := ""
	searchWord := query
	if searchWord == "" {
		if authors := joinAuthors(req.Authors); authors != "" {
			searchWord = authors
			searchField = "authorNameCn"
		}
	}

	form := url.Values{}
	form.Set("searchWord", searchWord)
	form.Set("searchField", searchField)
	form.Set("searchType", "0")
	form.Set("orderBy", "")
	form.Set("otherConditions", "")
	form.Set("analyzeWord", "")
	form.Set("actualSearchField", "")
	form.Set("language", "cn")
	form.Set("maxresult", strconv.Itoa(clampLimit(req.Limit)))
	form.Set("currentpage", strconv.Itoa(pageNum))
	form.Set("journalId", journalID)
	return form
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
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid hplpb search cursor")
	}
	for _, r := range cursor {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid hplpb search cursor")
		}
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 1 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid hplpb search cursor")
	}
	return n, nil
}

func (c *Client) newFormRequest(ctx context.Context, path string, form url.Values, rawQuery string) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
	if rawQuery != "" {
		requestURL.RawQuery = rawQuery
	}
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

func (c *Client) newGetRequest(ctx context.Context, path string) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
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
		return nil, apperr.New(apperr.CodeCaptcha, "hplpb captcha challenge")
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

// postFilterWorks applies conservative year/author/OA filters client-side.
func postFilterWorks(works []domain.Work, req provider.SearchRequest) []domain.Work {
	needAuthor := strings.TrimSpace(req.Query) != "" && hasAuthors(req.Authors)
	needYear := req.FromYear > 0 || req.ToYear > 0
	needOA := req.OpenAccessOnly
	if !needAuthor && !needYear && !needOA {
		return works
	}

	out := make([]domain.Work, 0, len(works))
	for _, work := range works {
		if needYear && !yearMatches(work.Year, req.FromYear, req.ToYear) {
			continue
		}
		if needAuthor && !authorsMatch(work.Authors, req.Authors) {
			continue
		}
		if needOA && !isOpenAccessWork(work) {
			continue
		}
		out = append(out, work)
	}
	return out
}

func hasAuthors(authors []string) bool {
	for _, a := range authors {
		if strings.TrimSpace(a) != "" {
			return true
		}
	}
	return false
}

func yearMatches(year, from, to int) bool {
	if year <= 0 {
		// Conservative: drop undated records when a year filter is active.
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

func authorsMatch(workAuthors []domain.Author, filters []string) bool {
	if len(workAuthors) == 0 {
		return false
	}
	for _, filter := range filters {
		f := strings.ToLower(strings.TrimSpace(filter))
		if f == "" {
			continue
		}
		for _, author := range workAuthors {
			name := strings.ToLower(strings.TrimSpace(author.Name))
			if name != "" && strings.Contains(name, f) {
				return true
			}
		}
	}
	return false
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
