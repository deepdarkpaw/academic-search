// Package crossref implements a typed Crossref REST adapter.
package crossref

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

// Client is a Crossref works search and DOI detail adapter.
type Client struct {
	http   *httpx.Client
	mailto string
}

// New creates a Crossref client bound to baseURL.
func New(baseURL string, httpClient *http.Client, userAgent, mailto string) (*Client, error) {
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{
		http:   httpClientX,
		mailto: strings.TrimSpace(mailto),
	}, nil
}

// Name returns the Crossref provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderCrossref
}

// Search queries Crossref /works with provider-neutral filters.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	query := url.Values{}
	if q := strings.TrimSpace(req.Query); q != "" {
		query.Set("query", q)
	}
	if len(req.Authors) > 0 {
		query.Set("query.author", strings.Join(req.Authors, " "))
	}
	// Crossref's cursor defaults can return date-ordered matches even for text queries.
	switch req.Sort {
	case "year":
		query.Set("sort", "published")
	case "citations":
		query.Set("sort", "is-referenced-by-count")
	default:
		if query.Has("query") || query.Has("query.author") {
			query.Set("sort", "score")
		}
	}
	if query.Has("sort") {
		query.Set("order", "desc")
	}
	query.Set("rows", strconv.Itoa(clampRows(req.Limit)))
	cursor := strings.TrimSpace(req.Cursor)
	if cursor == "" {
		cursor = "*"
	}
	query.Set("cursor", cursor)
	if filter := buildFilter(req); filter != "" {
		query.Set("filter", filter)
	}
	c.applyMailto(query)

	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, "/works", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "crossref search request", err)
	}

	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "crossref search")
	}

	retrievedAt := time.Now().UTC()
	works := make([]domain.Work, 0, len(payload.Message.Items))
	for _, item := range payload.Message.Items {
		work := mapWork(item, retrievedAt)
		// A Crossref full-text link can be commercial TDM or similarity checking.
		if req.OpenAccessOnly && work.ProviderRecords[0].Rights.Access == domain.AccessUnknown {
			continue
		}
		works = append(works, work)
	}
	scanned := len(payload.Message.Items)
	next := payload.Message.NextCursor
	if scanned < clampRows(req.Limit) || next == cursor {
		next = ""
	}
	return provider.SearchPage{Works: works, NextCursor: next, Scanned: scanned, Total: payload.Message.Total}, nil
}

// GetByDOI fetches one work by DOI from Crossref /works/{doi}.
func (c *Client) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}

	query := url.Values{}
	c.applyMailto(query)
	path := "/works/" + url.PathEscape(normalized)
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "crossref detail request", err)
	}

	var payload detailResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return domain.Work{}, mapTransportError(err, "crossref detail")
	}
	return mapWork(payload.Message, time.Now().UTC()), nil
}

func (c *Client) applyMailto(query url.Values) {
	if c.mailto != "" {
		query.Set("mailto", c.mailto)
	}
}

func clampRows(limit int) int {
	if limit <= 0 {
		return 25
	}
	if limit > 1000 {
		return 1000
	}
	return limit
}

func buildFilter(req provider.SearchRequest) string {
	parts := make([]string, 0, len(req.VenueISSNs)+3)
	for _, raw := range req.VenueISSNs {
		issn, ok := venue.NormalizeISSN(raw)
		if !ok {
			continue
		}
		parts = append(parts, "issn:"+issn)
	}
	if req.FromYear > 0 {
		parts = append(parts, fmt.Sprintf("from-pub-date:%04d-01-01", req.FromYear))
	}
	if req.ToYear > 0 {
		parts = append(parts, fmt.Sprintf("until-pub-date:%04d-12-31", req.ToYear))
	}
	if req.OpenAccessOnly {
		parts = append(parts, "has-license:true")
	}
	return strings.Join(parts, ",")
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
