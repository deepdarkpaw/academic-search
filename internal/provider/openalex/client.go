// Package openalex implements a typed OpenAlex REST adapter.
package openalex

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

// Client is an OpenAlex works search and DOI detail adapter.
type Client struct {
	http   *httpx.Client
	apiKey string
}

// New creates an OpenAlex client bound to baseURL.
func New(baseURL string, httpClient *http.Client, userAgent, apiKey string) (*Client, error) {
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{
		http:   httpClientX,
		apiKey: strings.TrimSpace(apiKey),
	}, nil
}

// Name returns the OpenAlex provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderOpenAlex
}

// Search queries OpenAlex /works with provider-neutral filters.
func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	query := url.Values{}
	if search := strings.TrimSpace(req.Query); search != "" {
		query.Set("search", search)
	}
	switch req.Sort {
	case "year":
		query.Set("sort", "publication_date:desc")
	case "citations":
		query.Set("sort", "cited_by_count:desc")
	}
	query.Set("per-page", strconv.Itoa(clampPerPage(req.Limit)))
	cursor := strings.TrimSpace(req.Cursor)
	if cursor == "" {
		cursor = "*"
	}
	query.Set("cursor", cursor)
	if filter := buildFilter(req); filter != "" {
		query.Set("filter", filter)
	}
	c.applyAPIKey(query)

	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, "/works", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "openalex search request", err)
	}

	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "openalex search")
	}

	retrievedAt := time.Now().UTC()
	works := make([]domain.Work, 0, len(payload.Results))
	for _, item := range payload.Results {
		works = append(works, mapWork(item, retrievedAt))
	}
	return provider.SearchPage{
		Works:      works,
		NextCursor: strings.TrimSpace(payload.Meta.NextCursor),
		Total:      payload.Meta.Count,
	}, nil
}

// GetByDOI fetches one work by DOI from OpenAlex /works/https://doi.org/{doi}.
func (c *Client) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}

	query := url.Values{}
	c.applyAPIKey(query)
	// Encode the full OpenAlex DOI work id safely as a single path segment.
	path := "/works/" + url.PathEscape("https://doi.org/"+normalized)
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "openalex detail request", err)
	}

	var payload openalexWork
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return domain.Work{}, mapTransportError(err, "openalex detail")
	}
	return mapWork(payload, time.Now().UTC()), nil
}

// GetByID fetches one work by a bare or URL-form OpenAlex work ID.
func (c *Client) GetByID(ctx context.Context, rawID string) (domain.Work, error) {
	id := extractOpenAlexWorkID(rawID)
	if id == "" {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid OpenAlex work ID")
	}
	query := url.Values{}
	c.applyAPIKey(query)
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, "/works/"+url.PathEscape(id), query)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "openalex detail request", err)
	}
	var payload openalexWork
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return domain.Work{}, mapTransportError(err, "openalex detail")
	}
	return mapWork(payload, time.Now().UTC()), nil
}

func (c *Client) applyAPIKey(query url.Values) {
	if c.apiKey != "" {
		query.Set("api_key", c.apiKey)
	}
}

func clampPerPage(limit int) int {
	if limit <= 0 {
		return 25
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func buildFilter(req provider.SearchRequest) string {
	parts := make([]string, 0, 5)
	var names []string
	for _, author := range req.Authors {
		// Commas and pipes delimit OpenAlex filters, not author name parts.
		name := strings.NewReplacer(",", " ", "|", " ", `"`, " ").Replace(author)
		if name = strings.Join(strings.Fields(name), " "); name != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		parts = append(parts, "raw_author_name.search:"+strings.Join(names, " AND "))
	}

	issns := make([]string, 0, len(req.VenueISSNs))
	for _, raw := range req.VenueISSNs {
		issn, ok := venue.NormalizeISSN(raw)
		if !ok {
			continue
		}
		issns = append(issns, issn)
	}
	if len(issns) > 0 {
		parts = append(parts, "primary_location.source.issn:"+strings.Join(issns, "|"))
	}
	if req.FromYear > 0 {
		parts = append(parts, fmt.Sprintf("from_publication_date:%04d-01-01", req.FromYear))
	}
	if req.ToYear > 0 {
		parts = append(parts, fmt.Sprintf("to_publication_date:%04d-12-31", req.ToYear))
	}
	if req.OpenAccessOnly {
		parts = append(parts, "is_oa:true")
	}
	return strings.Join(parts, ",")
}

func mapTransportError(err error, op string) error {
	var statusErr *httpx.StatusError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return apperr.New(apperr.CodeNotFound, op)
		case http.StatusTooManyRequests:
			return apperr.New(apperr.CodeRateLimited, op)
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.New(apperr.CodeAuthRequired, op)
		case http.StatusServiceUnavailable:
			if strings.Contains(strings.ToLower(statusErr.Body), "anonymous search is paused") {
				return apperr.New(apperr.CodeAnonymousSearchPaused, op)
			}
			return apperr.New(apperr.CodeProviderUnavailable, op)
		default:
			return apperr.New(apperr.CodeProviderUnavailable, op)
		}
	}
	return apperr.Wrap(apperr.CodeProviderUnavailable, op, redactAPIKey(err))
}

func redactAPIKey(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, marker := range []string{"api_key=", "apikey="} {
		searchFrom := 0
		for {
			relative := strings.Index(strings.ToLower(message[searchFrom:]), marker)
			if relative < 0 {
				break
			}
			start := searchFrom + relative + len(marker)
			end := start
			for end < len(message) && !strings.ContainsRune("& \"'\n\r\t)", rune(message[end])) {
				end++
			}
			message = message[:start] + "[redacted]" + message[end:]
			searchFrom = start + len("[redacted]")
		}
	}
	return errors.New(message)
}
