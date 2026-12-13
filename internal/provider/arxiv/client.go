// Package arxiv implements a typed arXiv Atom API adapter.
package arxiv

import (
	"bytes"
	"context"
	"encoding/xml"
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
	"academic-search/internal/provider/httpx"
)

const (
	maxResponseBytes int64 = 16 << 20
	defaultLimit           = 25
	maxLimit               = 100
)

// Client is an arXiv Atom search and ID detail adapter.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// New creates an arXiv client bound to baseURL.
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

// Name returns the arXiv provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderArXiv
}

// Search queries arXiv /api/query with provider-neutral filters.
// VenueISSNs are intentionally omitted (arXiv cannot filter journals reliably).
// OpenAccessOnly has no effect because arXiv records are free-to-read.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	start, err := parseStart(req.Cursor)
	if err != nil {
		return provider.SearchPage{}, err
	}
	maxResults := clampMaxResults(req.Limit)

	query := url.Values{}
	query.Set("search_query", buildSearchQuery(req))
	query.Set("start", strconv.Itoa(start))
	query.Set("max_results", strconv.Itoa(maxResults))
	if req.Sort == "year" {
		query.Set("sortBy", "submittedDate")
	} else {
		query.Set("sortBy", "relevance")
	}
	query.Set("sortOrder", "descending")

	httpReq, err := c.newRequest(ctx, "/api/query", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "arxiv search request", err)
	}

	var feed atomFeed
	if err := c.doXML(httpReq, &feed); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "arxiv search")
	}

	retrievedAt := time.Now().UTC()
	works := make([]domain.Work, 0, len(feed.Entries))
	for _, entry := range feed.Entries {
		works = append(works, mapWork(entry, retrievedAt))
	}

	nextCursor := ""
	if len(feed.Entries) > 0 && start+len(feed.Entries) < feed.TotalResults {
		nextCursor = strconv.Itoa(start + len(feed.Entries))
	}

	return provider.SearchPage{
		Works:      works,
		NextCursor: nextCursor,
	}, nil
}

// GetByDOI resolves a DataCite arXiv DOI to the preprint rather than the
// distinct journal DOI that can appear in the Atom entry.
func (c *Client) GetByDOI(ctx context.Context, raw string) (domain.Work, error) {
	doi, ok := domain.NormalizeDOI(raw)
	id, arxivDOI := strings.CutPrefix(doi, "10.48550/arxiv.")
	if !ok || !arxivDOI || (!modernArXivID.MatchString(id) && !legacyArXivID.MatchString(id)) {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid arXiv DOI")
	}
	work, err := c.GetByArXivID(ctx, id)
	if err != nil {
		return domain.Work{}, err
	}
	work.DOI, work.ID = doi, "doi:"+doi
	work.Provenance["doi"] = []domain.FieldSource{{Provider: c.Name(), RecordID: id, SourceURL: "https://doi.org/" + doi, RetrievedAt: time.Now().UTC()}}
	return work, nil
}

// GetByArXivID fetches one work by modern or legacy arXiv identifier.
func (c *Client) GetByArXivID(ctx context.Context, arxivID string) (domain.Work, error) {
	id, ok := normalizeArXivID(arxivID)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid arxiv id")
	}

	query := url.Values{}
	query.Set("id_list", id)
	query.Set("start", "0")
	query.Set("max_results", "1")

	httpReq, err := c.newRequest(ctx, "/api/query", query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "arxiv detail request", err)
	}

	var feed atomFeed
	if err := c.doXML(httpReq, &feed); err != nil {
		return domain.Work{}, mapTransportError(err, "arxiv detail")
	}
	if len(feed.Entries) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "arxiv work not found")
	}
	work := mapWork(feed.Entries[0], time.Now().UTC())
	actual := work.ExternalIDs[domain.ProviderArXiv]
	if actual != id && !strings.HasPrefix(actual, id+"v") {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "arxiv returned a different ID")
	}
	return work, nil
}

func (c *Client) newRequest(ctx context.Context, path string, query url.Values) (*http.Request, error) {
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
	request.Header.Set("Accept", "application/atom+xml")
	return request, nil
}

func (c *Client) doXML(request *http.Request, output any) error {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("send provider request: %w", err)
	}
	defer response.Body.Close()

	reader := io.LimitReader(response.Body, maxResponseBytes+1)
	body, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read provider response: %w", err)
	}
	if int64(len(body)) > maxResponseBytes {
		return fmt.Errorf("decode provider response: response exceeds %d bytes", maxResponseBytes)
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > 4096 {
			snippet = snippet[:4096]
		}
		return &httpx.StatusError{
			StatusCode: response.StatusCode,
			Status:     response.Status,
			RetryAfter: response.Header.Get("Retry-After"),
			Body:       strings.TrimSpace(snippet),
		}
	}

	decoder := xml.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode provider response: %w", err)
	}
	if err := rejectTrailingXML(decoder); err != nil {
		return err
	}
	return nil
}

func rejectTrailingXML(decoder *xml.Decoder) error {
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode provider response: %w", err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return fmt.Errorf("decode provider response: trailing XML content")
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			// ignore non-element trailing noise
		default:
			return fmt.Errorf("decode provider response: trailing XML content")
		}
	}
}

func buildSearchQuery(req provider.SearchRequest) string {
	parts := make([]string, 0, 2+len(req.Authors))

	// Only user-quoted spans are phrases. Requiring a literal match on a
	// complete natural-language query eliminated otherwise relevant papers.
	for i, span := range strings.Split(req.Query, `"`) {
		terms := strings.Fields(span)
		if i%2 == 1 && len(terms) > 0 {
			terms = []string{strings.Join(terms, " ")}
		}
		for _, term := range terms {
			parts = append(parts, `all:"`+escapeTerm(term)+`"`)
		}
	}
	for _, author := range req.Authors {
		if a := strings.TrimSpace(author); a != "" {
			parts = append(parts, `au:"`+escapeTerm(a)+`"`)
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "all:*")
	}
	if yearExpr := buildSubmittedDateExpr(req.FromYear, req.ToYear); yearExpr != "" {
		parts = append(parts, yearExpr)
	}
	return strings.Join(parts, " AND ")
}

func buildSubmittedDateExpr(fromYear, toYear int) string {
	if fromYear <= 0 && toYear <= 0 {
		return ""
	}
	from := "000001010000"
	to := "999912312359"
	if fromYear > 0 {
		from = fmt.Sprintf("%04d01010000", fromYear)
	}
	if toYear > 0 {
		to = fmt.Sprintf("%04d12312359", toYear)
	}
	return fmt.Sprintf("submittedDate:[%s TO %s]", from, to)
}

func escapeTerm(s string) string {
	// Escape backslash first so quotes remain single-escaped.
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func clampMaxResults(limit int) int {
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
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid arxiv search cursor")
	}
	for _, r := range cursor {
		if !unicode.IsDigit(r) {
			return 0, apperr.New(apperr.CodeInvalidArgument, "invalid arxiv search cursor")
		}
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, apperr.New(apperr.CodeInvalidArgument, "invalid arxiv search cursor")
	}
	return n, nil
}

func mapTransportError(err error, op string) error {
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
