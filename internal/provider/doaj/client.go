// Package doaj searches the Directory of Open Access Journals' public v4 API.
package doaj

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/httpx"
	"academic-search/internal/venue"
)

const (
	maxPageSize = 50
	maxWindow   = 1000
)

// Client uses the public DOAJ article metadata and detail APIs.
type Client struct{ http *httpx.Client }

func New(baseURL string, client *http.Client, userAgent string) (*Client, error) {
	h, err := httpx.New(baseURL, client, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{http: h}, nil
}

func (*Client) Name() domain.Provider { return domain.ProviderDOAJ }

func (c *Client) Search(ctx context.Context, in provider.SearchRequest) (provider.SearchPage, error) {
	query, err := buildQuery(in)
	if err != nil {
		return provider.SearchPage{}, err
	}
	pageNumber := 1
	if in.Cursor != "" {
		n, err := strconv.Atoi(in.Cursor)
		if err != nil || n < 1 || strconv.Itoa(n) != in.Cursor {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidCursor, "invalid DOAJ page number")
		}
		pageNumber = n
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 25
	}
	limit = min(limit, maxPageSize)
	if pageNumber > (maxWindow-1)/limit+1 {
		return provider.SearchPage{}, apperr.New(apperr.CodeCapped, "DOAJ search exposes at most 1000 matches per query")
	}
	params := url.Values{"page": {strconv.Itoa(pageNumber)}, "pageSize": {strconv.Itoa(limit)}}
	var result struct {
		Total   int64    `json:"total"`
		Results []record `json:"results"`
	}
	if err := c.get(ctx, "/api/v4/search/articles/"+url.PathEscape(query), params, &result); err != nil {
		return provider.SearchPage{}, err
	}
	offset := (pageNumber - 1) * limit
	n := min(len(result.Results), maxWindow-offset)
	if len(result.Results) > limit || result.Total < 0 || (n == 0 && result.Total > int64(offset)) {
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "DOAJ returned an inconsistent search page")
	}
	out := provider.SearchPage{Total: result.Total, Scanned: n}
	seenThrough := offset + n
	if result.Total > int64(seenThrough) {
		if seenThrough >= maxWindow {
			out.Capped = true
		} else if n == limit {
			out.NextCursor = strconv.Itoa(pageNumber + 1)
		} else {
			return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "DOAJ ended a search before the reported total")
		}
	}
	now := time.Now().UTC()
	for _, r := range result.Results[:n] {
		if w := mapWork(r, now); w.ID != "" {
			out.Works = append(out.Works, w)
		}
	}
	return out, nil
}

// GetByID resolves DOAJ-only records, including articles without a DOI.
func (c *Client) GetByID(ctx context.Context, raw string) (domain.Work, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if !isRecordID(id) {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOAJ article ID")
	}
	var r record
	if err := c.get(ctx, "/api/v4/articles/"+id, nil, &r); err != nil {
		return domain.Work{}, err
	}
	if r.ID != id || strings.TrimSpace(r.BibJSON.Title) == "" {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "DOAJ article not found")
	}
	return mapWork(r, time.Now().UTC()), nil
}

func (c *Client) get(ctx context.Context, path string, query url.Values, target any) error {
	req, err := c.http.NewRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return apperr.Wrap(apperr.CodeProviderUnavailable, "create DOAJ request", err)
	}
	if err := c.http.DoJSON(req, target); err != nil {
		var status *httpx.StatusError
		if errors.As(err, &status) {
			switch status.StatusCode {
			case http.StatusTooManyRequests:
				return apperr.New(apperr.CodeRateLimited, "DOAJ rate limited the request")
			case http.StatusNotFound:
				return apperr.New(apperr.CodeNotFound, "DOAJ article not found")
			case http.StatusBadRequest:
				return apperr.New(apperr.CodeInvalidArgument, "DOAJ rejected the search query")
			}
		}
		return apperr.Wrap(apperr.CodeProviderUnavailable, "DOAJ query failed", err)
	}
	return nil
}

func buildQuery(in provider.SearchRequest) (string, error) {
	var terms []string
	// Escape literal terms for the DOAJ search grammar. Only explicitly
	// quoted spans are phrases; don't pass provider-specific operators through.
	for i, token := range strings.Split(in.Query, `"`) {
		words := strings.Fields(token)
		if i%2 == 1 && len(words) != 0 {
			words = []string{strings.Join(words, " ")}
		}
		for _, word := range words {
			// Do not match a term solely in a journal title or subject taxonomy.
			v := quote(word)
			terms = append(terms, "(title:"+v+" OR abstract:"+v+" OR bibjson.keywords:"+v+")")
		}
	}
	var journals []string
	for _, raw := range in.VenueISSNs {
		issn, ok := venue.NormalizeISSN(raw)
		if !ok {
			return "", apperr.New(apperr.CodeInvalidArgument, "invalid DOAJ ISSN")
		}
		journals = append(journals, "issn:"+quote(issn))
	}
	if len(journals) != 0 {
		terms = append(terms, "("+strings.Join(journals, " OR ")+")")
	}
	for _, author := range in.Authors {
		if a := strings.TrimSpace(author); a != "" {
			terms = append(terms, "bibjson.author.name:"+quote(a))
		}
	}
	if len(terms) == 0 {
		return "", apperr.New(apperr.CodeInvalidArgument, "a search term, journal or author is required")
	}
	if in.FromYear > 0 || in.ToYear > 0 {
		to := in.ToYear
		if to == 0 {
			to = 9999
		}
		terms = append(terms, fmt.Sprintf("bibjson.year:[%04d TO %04d]", in.FromYear, to))
	}
	return strings.Join(terms, " AND "), nil
}

func quote(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
