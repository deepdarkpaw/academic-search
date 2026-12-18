package wos

import (
	"context"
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
)

type Client struct {
	http     *httpx.Client
	apiKey   string
	database string
}

func New(baseURL string, httpClient *http.Client, userAgent, apiKey, database string) (*Client, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "wos api key is required")
	}
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	db := strings.TrimSpace(database)
	if db == "" {
		db = "WOS"
	}
	return &Client{http: httpClientX, apiKey: key, database: db}, nil
}

func (c *Client) Name() domain.Provider { return domain.ProviderWOS }

func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	page := 1
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 1 {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "invalid wos cursor")
		}
		page = n
	}
	limit := provider.KnownCapability(domain.ProviderWOS).ClampPageSize(req.Limit)
	query := url.Values{}
	query.Set("q", buildQuery(req))
	query.Set("db", c.database)
	query.Set("limit", strconv.Itoa(limit))
	query.Set("page", strconv.Itoa(page))
	httpReq, err := c.http.NewRequestWithHeaders(ctx, http.MethodGet, "/apis/wos-starter/v1/documents", query, http.Header{"X-ApiKey": []string{c.apiKey}})
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "wos search request", err)
	}
	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "wos search")
	}
	retrieved := time.Now().UTC()
	works := make([]domain.Work, 0, len(payload.Hits))
	for _, hit := range payload.Hits {
		works = append(works, mapWork(hit, retrieved))
	}
	next := ""
	if payload.Metadata.Total > 0 && page*payload.Metadata.Limit < payload.Metadata.Total && len(payload.Hits) > 0 {
		next = strconv.Itoa(page + 1)
	}
	return provider.SearchPage{Works: works, NextCursor: next, Total: int64(payload.Metadata.Total), Scanned: len(payload.Hits)}, nil
}

func (c *Client) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}
	page, err := c.Search(ctx, provider.SearchRequest{Query: `DO="` + normalized + `"`, Limit: 1})
	if err != nil {
		return domain.Work{}, err
	}
	if len(page.Works) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "wos document not found")
	}
	return page.Works[0], nil
}

func buildQuery(req provider.SearchRequest) string {
	parts := make([]string, 0, 4)
	if q := strings.TrimSpace(req.Query); q != "" {
		if strings.Contains(q, "=") {
			parts = append(parts, q)
		} else {
			parts = append(parts, `TS="`+escapeWOS(q)+`"`)
		}
	}
	if len(req.Authors) > 0 {
		parts = append(parts, `AU="`+escapeWOS(strings.Join(req.Authors, " "))+`"`)
	}
	if len(req.VenueISSNs) > 0 {
		parts = append(parts, `IS="`+escapeWOS(req.VenueISSNs[0])+`"`)
	}
	if req.FromYear > 0 || req.ToYear > 0 {
		from, to := req.FromYear, req.ToYear
		if from <= 0 {
			from = to
		}
		if to <= 0 {
			to = from
		}
		if from == to {
			parts = append(parts, fmt.Sprintf("PY=%d", from))
		} else {
			parts = append(parts, fmt.Sprintf("PY=(%d-%d)", from, to))
		}
	}
	if len(parts) == 0 {
		return "TS=*"
	}
	return strings.Join(parts, " AND ")
}

func escapeWOS(s string) string {
	return strings.ReplaceAll(s, `"`, "")
}

func mapTransportError(err error, op string) error {
	var statusErr *httpx.StatusError
	if err != nil {
		if se, ok := err.(*httpx.StatusError); ok {
			statusErr = se
		}
	}
	if statusErr != nil {
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return apperr.Wrap(apperr.CodeNotFound, op, err)
		case http.StatusTooManyRequests:
			return apperr.Wrap(apperr.CodeQuotaLimited, op, err)
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.Wrap(apperr.CodeAuthRequired, op, err)
		}
	}
	return apperr.Wrap(apperr.CodeProviderUnavailable, op, err)
}

type searchResponse struct {
	Metadata struct {
		Total int `json:"total"`
		Page  int `json:"page"`
		Limit int `json:"limit"`
	} `json:"metadata"`
	Hits []wosHit `json:"hits"`
}

type wosHit struct {
	UID    string    `json:"uid"`
	Title  string    `json:"title"`
	Types  []string  `json:"types"`
	Source wosSource `json:"source"`
	Names  *struct {
		Authors []struct {
			DisplayName string `json:"displayName"`
		} `json:"authors"`
	} `json:"names"`
	Abstract    string `json:"abstract"`
	Identifiers *struct {
		DOI   string `json:"doi"`
		ISSN  string `json:"issn"`
		EISSN string `json:"eissn"`
	} `json:"identifiers"`
	Citations []struct {
		Count               int `json:"count"`
		CitingArticlesCount int `json:"citingArticlesCount"`
	} `json:"citations"`
}

type wosSource struct {
	SourceTitle string `json:"sourceTitle"`
	PublishYear int    `json:"publishYear"`
}

func mapWork(hit wosHit, retrieved time.Time) domain.Work {
	authors := make([]domain.Author, 0)
	if hit.Names != nil {
		for _, a := range hit.Names.Authors {
			if name := strings.TrimSpace(a.DisplayName); name != "" {
				authors = append(authors, domain.Author{Name: name})
			}
		}
	}
	citations := int64(0)
	for _, c := range hit.Citations {
		if n := c.CitingArticlesCount; n > 0 {
			citations = int64(n)
			break
		}
		if c.Count > 0 {
			citations = int64(c.Count)
		}
	}
	var doi string
	var issns []string
	if hit.Identifiers != nil {
		doi = hit.Identifiers.DOI
		issns = []string{hit.Identifiers.ISSN, hit.Identifiers.EISSN}
	}
	work := domain.Work{
		ID:            "wos:" + strings.TrimSpace(hit.UID),
		DOI:           doi,
		Title:         strings.TrimSpace(hit.Title),
		VenueISSNs:    issns,
		VenueName:     hit.Source.SourceTitle,
		Authors:       authors,
		Abstract:      strings.TrimSpace(hit.Abstract),
		Year:          hit.Source.PublishYear,
		CitationCount: citations,
		ExternalIDs:   map[domain.Provider]string{domain.ProviderWOS: strings.TrimSpace(hit.UID)},
		ProviderRecords: []domain.ProviderRecord{{
			Provider: domain.ProviderWOS, OriginalID: strings.TrimSpace(hit.UID), RetrievedAt: retrieved,
		}},
	}
	if normalized, ok := domain.NormalizeDOI(doi); ok {
		work.DOI = normalized
		work.ID = "doi:" + normalized
	}
	return work
}
