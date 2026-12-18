package sciencedirect

import (
	"context"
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
	http      *httpx.Client
	apiKey    string
	instToken string
}

func New(baseURL string, httpClient *http.Client, userAgent, apiKey, instToken string) (*Client, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "sciencedirect api key is required")
	}
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{http: httpClientX, apiKey: key, instToken: strings.TrimSpace(instToken)}, nil
}

func (c *Client) Name() domain.Provider { return domain.ProviderScienceDirect }

func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	start := 0
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 0 {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "invalid sciencedirect cursor")
		}
		start = n
	}
	count := provider.KnownCapability(domain.ProviderScienceDirect).ClampPageSize(req.Limit)
	if start >= 6000 {
		return provider.SearchPage{}, apperr.New(apperr.CodeCapped, "sciencedirect result window exceeded")
	}
	if start+count > 6000 {
		count = 6000 - start
	}
	query := url.Values{}
	query.Set("query", buildQuery(req))
	query.Set("start", strconv.Itoa(start))
	query.Set("count", strconv.Itoa(count))
	headers := http.Header{"X-ELS-APIKey": []string{c.apiKey}}
	if c.instToken != "" {
		headers.Set("X-ELS-Insttoken", c.instToken)
	}
	httpReq, err := c.http.NewRequestWithHeaders(ctx, http.MethodGet, "/content/search/sciencedirect", query, headers)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "sciencedirect search request", err)
	}
	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "sciencedirect search")
	}
	retrieved := time.Now().UTC()
	entries := payload.SearchResults.Entry
	works := make([]domain.Work, 0, len(entries))
	for _, entry := range entries {
		works = append(works, mapWork(entry, retrieved, c.instToken != ""))
	}
	total := payload.SearchResults.total()
	next := ""
	nextStart := start + len(entries)
	if len(entries) > 0 && nextStart < 6000 && (total == 0 || nextStart < total) {
		next = strconv.Itoa(nextStart)
	}
	return provider.SearchPage{Works: works, NextCursor: next, Total: int64(total), Scanned: len(entries)}, nil
}

func (c *Client) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}
	page, err := c.Search(ctx, provider.SearchRequest{Query: "DOI(" + normalized + ")", Limit: 1})
	if err != nil {
		return domain.Work{}, err
	}
	if len(page.Works) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "sciencedirect document not found")
	}
	return page.Works[0], nil
}

func (c *Client) FindFullText(ctx context.Context, doi string) ([]domain.FullTextCandidate, error) {
	work, err := c.GetByDOI(ctx, doi)
	if err != nil {
		return nil, err
	}
	return work.FullTextCandidates, nil
}

func buildQuery(req provider.SearchRequest) string {
	parts := make([]string, 0, 4)
	if q := strings.TrimSpace(req.Query); q != "" {
		if strings.Contains(q, "(") {
			parts = append(parts, q)
		} else {
			parts = append(parts, `title-abstr-key(`+q+`)`)
		}
	}
	if len(req.Authors) > 0 {
		parts = append(parts, `authors(`+strings.Join(req.Authors, " ")+`)`)
	}
	if len(req.VenueISSNs) > 0 {
		parts = append(parts, `issn(`+strings.ReplaceAll(req.VenueISSNs[0], "-", "")+`)`)
	}
	if req.FromYear > 0 && req.ToYear > 0 {
		parts = append(parts, `pub-date AFT `+strconv.Itoa(req.FromYear)+` AND pub-date BEF `+strconv.Itoa(req.ToYear+1))
	} else if req.FromYear > 0 {
		parts = append(parts, `pub-date AFT `+strconv.Itoa(req.FromYear-1))
	} else if req.ToYear > 0 {
		parts = append(parts, `pub-date BEF `+strconv.Itoa(req.ToYear+1))
	}
	if req.OpenAccessOnly {
		parts = append(parts, "openaccess(1)")
	}
	if len(parts) == 0 {
		return "title-abstr-key(*)"
	}
	return strings.Join(parts, " AND ")
}

func mapTransportError(err error, op string) error {
	if se, ok := err.(*httpx.StatusError); ok {
		switch se.StatusCode {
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
	SearchResults sdResults `json:"search-results"`
}

type sdResults struct {
	TotalResults string    `json:"opensearch:totalResults"`
	StartIndex   string    `json:"opensearch:startIndex"`
	ItemsPerPage string    `json:"opensearch:itemsPerPage"`
	Entry        []sdEntry `json:"entry"`
}

func (s sdResults) total() int {
	n, _ := strconv.Atoi(s.TotalResults)
	return n
}

type sdEntry struct {
	Identifier      string `json:"dc:identifier"`
	Title           string `json:"dc:title"`
	Creator         string `json:"dc:creator"`
	PublicationName string `json:"prism:publicationName"`
	ISSN            string `json:"prism:issn"`
	EISSN           string `json:"prism:eIssn"`
	CoverDate       string `json:"prism:coverDate"`
	DOI             string `json:"prism:doi"`
	URL             string `json:"prism:url"`
	Description     string `json:"dc:description"`
	PII             string `json:"pii"`
	OpenAccess      any    `json:"openaccess"`
	CitedBy         string `json:"citedby-count"`
	Link            []struct {
		Ref  string `json:"@ref"`
		Href string `json:"@href"`
	} `json:"link"`
}

func mapWork(entry sdEntry, retrieved time.Time, entitled bool) domain.Work {
	authors := []domain.Author{}
	if name := strings.TrimSpace(entry.Creator); name != "" {
		authors = append(authors, domain.Author{Name: name})
	}
	year := 0
	if len(entry.CoverDate) >= 4 {
		year, _ = strconv.Atoi(entry.CoverDate[:4])
	}
	citations, _ := strconv.ParseInt(entry.CitedBy, 10, 64)
	ids := map[domain.Provider]string{}
	if pii := strings.TrimSpace(entry.PII); pii != "" {
		ids[domain.ProviderScienceDirect] = pii
	}
	work := domain.Work{
		Title:         strings.TrimSpace(entry.Title),
		VenueISSNs:    []string{entry.ISSN, entry.EISSN},
		VenueName:     entry.PublicationName,
		DOI:           entry.DOI,
		Authors:       authors,
		Abstract:      strings.TrimSpace(entry.Description),
		Year:          year,
		CitationCount: citations,
		ExternalIDs:   ids,
		ProviderRecords: []domain.ProviderRecord{{
			Provider: domain.ProviderScienceDirect, OriginalID: firstNonEmpty(entry.PII, entry.Identifier), RetrievedAt: retrieved,
		}},
	}
	if doi, ok := domain.NormalizeDOI(entry.DOI); ok {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if pii := strings.TrimSpace(entry.PII); pii != "" {
		work.ID = "sciencedirect:" + pii
	}
	pdfURL := ""
	landing := strings.TrimSpace(entry.URL)
	for _, link := range entry.Link {
		switch link.Ref {
		case "self":
			pdfURL = link.Href
		case "scidir":
			if landing == "" {
				landing = link.Href
			}
		}
	}
	open := isOpen(entry.OpenAccess)
	if pdfURL != "" && (open || entitled) {
		auth := domain.AuthAPIKey
		required := []domain.AuthRequirement{domain.AuthAPIKey}
		access := domain.AccessOfficialAPI
		// The search API's open flag is not a license. This endpoint
		// still requires the provider's API key even for an OA paper.
		if !open {
			required = append(required, domain.AuthInstitutionToken)
			auth = domain.AuthInstitutionToken
		}
		work.FullTextCandidates = append(work.FullTextCandidates, domain.FullTextCandidate{
			Provider: domain.ProviderScienceDirect, URL: pdfURL, LandingPageURL: landing,
			Version: domain.VersionPublished, Rights: domain.RightsStatus{Access: access, Evidence: "sciencedirect search link"},
			Auth: auth, RequiredAuth: required, ArtifactKind: domain.ArtifactPDF, Confidence: 0.55, MIMEType: "application/pdf",
		})
	} else if landing != "" {
		work.FullTextCandidates = append(work.FullTextCandidates, domain.FullTextCandidate{
			Provider: domain.ProviderScienceDirect, LandingPageURL: landing, URL: landing,
			Version: domain.VersionPublished, Rights: domain.RightsStatus{Access: domain.AccessLandingPage, Evidence: "sciencedirect landing page"},
			Auth: domain.AuthNone, ArtifactKind: domain.ArtifactLanding, Confidence: 0.2,
		})
	}
	return work
}

func isOpen(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "1" || strings.EqualFold(t, "true")
	case float64:
		return t == 1
	}
	return false
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
