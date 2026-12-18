package springer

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
	http *httpx.Client
	key  string
	plan string
}

func New(baseURL string, httpClient *http.Client, userAgent, apiKey, plan string) (*Client, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "springer api key is required")
	}
	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{http: httpClientX, key: key, plan: strings.TrimSpace(plan)}, nil
}

func (c *Client) Name() domain.Provider { return domain.ProviderSpringer }

func (c *Client) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	start := 1
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 1 {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "invalid springer cursor")
		}
		start = n
	}
	capab := provider.WithSpringerPlan(provider.KnownCapability(domain.ProviderSpringer), c.plan)
	pageSize := capab.ClampPageSize(req.Limit)
	query := url.Values{}
	query.Set("q", buildQuery(req))
	query.Set("api_key", c.key)
	query.Set("s", strconv.Itoa(start))
	query.Set("p", strconv.Itoa(pageSize))
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, "/meta/v2/json", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "springer search request", err)
	}
	var payload searchResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return provider.SearchPage{}, mapTransportError(err, "springer search")
	}
	retrieved := time.Now().UTC()
	works := make([]domain.Work, 0, len(payload.Records))
	for _, rec := range payload.Records {
		works = append(works, mapWork(rec, retrieved))
	}
	total := payload.total()
	next := ""
	if total > 0 && start+len(payload.Records)-1 < total && len(payload.Records) > 0 {
		next = strconv.Itoa(start + pageSize)
	}
	return provider.SearchPage{Works: works, NextCursor: next, Total: int64(total), Scanned: len(payload.Records)}, nil
}

func (c *Client) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}
	page, err := c.Search(ctx, provider.SearchRequest{Query: "doi:" + normalized, Limit: 1})
	if err != nil {
		return domain.Work{}, err
	}
	if len(page.Works) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "springer document not found")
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
		parts = append(parts, q)
	}
	if len(req.Authors) > 0 {
		parts = append(parts, `name:"`+strings.Join(req.Authors, " ")+`"`)
	}
	if len(req.VenueISSNs) > 0 {
		parts = append(parts, "issn:"+req.VenueISSNs[0])
	}
	if req.FromYear > 0 {
		parts = append(parts, "onlinedatefrom:"+strconv.Itoa(req.FromYear)+"-01-01")
	}
	if req.ToYear > 0 {
		parts = append(parts, "onlinedateto:"+strconv.Itoa(req.ToYear)+"-12-31")
	}
	if req.OpenAccessOnly {
		parts = append(parts, "openaccess:true")
	}
	if len(parts) == 0 {
		return "*:*"
	}
	return strings.Join(parts, " ")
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
	Result []struct {
		Total            string `json:"total"`
		Start            string `json:"start"`
		PageLength       string `json:"pageLength"`
		RecordsDisplayed string `json:"recordsDisplayed"`
	} `json:"result"`
	Records []springerRecord `json:"records"`
}

func (r searchResponse) total() int {
	if len(r.Result) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(r.Result[0].Total)
	return n
}

type springerRecord struct {
	Title           string `json:"title"`
	DOI             string `json:"doi"`
	Abstract        string `json:"abstract"`
	PublicationDate string `json:"publicationDate"`
	PublicationName string `json:"publicationName"`
	ISSN            string `json:"issn"`
	EISSN           string `json:"eIssn"`
	OpenAccess      any    `json:"openaccess"`
	URL             []struct {
		Format string `json:"format"`
		Value  string `json:"value"`
	} `json:"url"`
	Creators []struct {
		Creator string `json:"creator"`
	} `json:"creators"`
}

func mapWork(rec springerRecord, retrieved time.Time) domain.Work {
	authors := make([]domain.Author, 0, len(rec.Creators))
	for _, c := range rec.Creators {
		if name := strings.TrimSpace(c.Creator); name != "" {
			authors = append(authors, domain.Author{Name: name})
		}
	}
	year := 0
	if len(rec.PublicationDate) >= 4 {
		year, _ = strconv.Atoi(rec.PublicationDate[:4])
	}
	work := domain.Work{
		Title:       strings.TrimSpace(rec.Title),
		VenueISSNs:  []string{rec.ISSN, rec.EISSN},
		VenueName:   rec.PublicationName,
		DOI:         rec.DOI,
		Authors:     authors,
		Abstract:    strings.TrimSpace(rec.Abstract),
		Year:        year,
		ExternalIDs: map[domain.Provider]string{},
		ProviderRecords: []domain.ProviderRecord{{
			Provider: domain.ProviderSpringer, OriginalID: rec.DOI, RetrievedAt: retrieved,
		}},
	}
	if doi, ok := domain.NormalizeDOI(rec.DOI); ok {
		work.DOI = doi
		work.ID = "doi:" + doi
		work.ExternalIDs[domain.ProviderSpringer] = doi
	}
	for _, u := range rec.URL {
		target := strings.TrimSpace(u.Value)
		if target == "" {
			continue
		}
		kind, access := domain.ArtifactLanding, domain.AccessLandingPage
		direct, landing := "", target
		switch strings.ToLower(strings.TrimSpace(u.Format)) {
		case "pdf":
			kind, access = domain.ArtifactPDF, domain.AccessUnknown
			direct, landing = target, ""
			// A format is not an entitlement, and OA alone is not a license.
			if isOpenAccess(rec.OpenAccess) {
				access = domain.AccessFreeToRead
			}
		case "html":
			kind = domain.ArtifactHTML
		}
		work.FullTextCandidates = append(work.FullTextCandidates, domain.FullTextCandidate{
			Provider: domain.ProviderSpringer, URL: direct, LandingPageURL: landing, Version: domain.VersionPublished,
			Rights: domain.RightsStatus{Access: access, Evidence: "springer meta url format=" + u.Format},
			Auth:   domain.AuthNone, ArtifactKind: kind, Confidence: 0.6, MIMEType: mimeForKind(kind),
		})
	}
	return work
}

func isOpenAccess(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true")
	}
	return false
}

func mimeForKind(kind domain.ArtifactKind) string {
	switch kind {
	case domain.ArtifactPDF:
		return "application/pdf"
	case domain.ArtifactHTML:
		return "text/html"
	default:
		return ""
	}
}
