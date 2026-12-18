package ieee

import (
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"academic-search/internal/domain"
)

// searchResponse is the typed IEEE article search envelope.
type searchResponse struct {
	TotalRecords int           `json:"total_records"`
	Articles     []ieeeArticle `json:"articles"`
}

// detailResponse accepts either a bare article object or an articles array wrapper.
type detailResponse struct {
	// Inline article fields (same shape as ieeeArticle) for object responses.
	ArticleNumber    string      `json:"article_number"`
	Title            string      `json:"title"`
	Abstract         string      `json:"abstract"`
	PublicationYear  string      `json:"publication_year"`
	PublicationTitle string      `json:"publication_title"`
	ISSN             string      `json:"issn"`
	DOI              string      `json:"doi"`
	HTMLURL          string      `json:"html_url"`
	PDFURL           string      `json:"pdf_url"`
	AccessType       string      `json:"access_type"`
	CitingPaperCount flexInt     `json:"citing_paper_count"`
	Authors          ieeeAuthors `json:"authors"`

	// Wrapper form: {"articles":[{...}]}
	Articles []ieeeArticle `json:"articles"`
}

func (d detailResponse) article() (ieeeArticle, bool) {
	if len(d.Articles) > 0 {
		return d.Articles[0], true
	}
	if strings.TrimSpace(d.ArticleNumber) != "" || strings.TrimSpace(d.Title) != "" || strings.TrimSpace(d.DOI) != "" {
		return ieeeArticle{
			ArticleNumber:    d.ArticleNumber,
			Title:            d.Title,
			Abstract:         d.Abstract,
			PublicationYear:  d.PublicationYear,
			PublicationTitle: d.PublicationTitle,
			ISSN:             d.ISSN,
			DOI:              d.DOI,
			HTMLURL:          d.HTMLURL,
			PDFURL:           d.PDFURL,
			AccessType:       d.AccessType,
			CitingPaperCount: d.CitingPaperCount,
			Authors:          d.Authors,
		}, true
	}
	return ieeeArticle{}, false
}

type ieeeArticle struct {
	ArticleNumber    string      `json:"article_number"`
	Title            string      `json:"title"`
	Abstract         string      `json:"abstract"`
	PublicationYear  string      `json:"publication_year"`
	PublicationTitle string      `json:"publication_title"`
	ISSN             string      `json:"issn"`
	DOI              string      `json:"doi"`
	HTMLURL          string      `json:"html_url"`
	PDFURL           string      `json:"pdf_url"`
	AccessType       string      `json:"access_type"`
	CitingPaperCount flexInt     `json:"citing_paper_count"`
	Authors          ieeeAuthors `json:"authors"`
}

type ieeeAuthors struct {
	Authors []ieeeAuthor `json:"authors"`
}

type ieeeAuthor struct {
	FullName    string  `json:"full_name"`
	FirstName   string  `json:"first_name"`
	LastName    string  `json:"last_name"`
	AuthorOrder flexInt `json:"author_order"`
}

// flexInt accepts JSON numbers or numeric strings used by IEEE responses.
type flexInt int64

func (v *flexInt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*v = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			*v = 0
			return nil
		}
		n, err := strconv.ParseInt(str, 10, 64)
		if err != nil {
			return err
		}
		*v = flexInt(n)
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*v = flexInt(n)
	return nil
}

func mapWork(item ieeeArticle, retrievedAt time.Time) domain.Work {
	articleNumber := strings.TrimSpace(item.ArticleNumber)
	doi, doiOK := domain.NormalizeDOI(item.DOI)
	title := strings.TrimSpace(item.Title)
	abstract := strings.TrimSpace(item.Abstract)
	year := parseYear(item.PublicationYear)
	authors := mapAuthors(item.Authors.Authors)
	citations := int64(item.CitingPaperCount)

	htmlURL := strings.TrimSpace(item.HTMLURL)
	pdfURL := strings.TrimSpace(item.PDFURL)
	accessType := strings.TrimSpace(item.AccessType)

	sourceURL := htmlURL
	if sourceURL == "" && doiOK {
		sourceURL = "https://doi.org/" + doi
	}

	originalID := articleNumber
	if originalID == "" && doiOK {
		originalID = doi
	}

	rights := rightsFromAccessType(accessType, retrievedAt)
	record := domain.ProviderRecord{
		Provider:    domain.ProviderIEEE,
		OriginalID:  originalID,
		SourceURL:   sourceURL,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		VenueISSNs:      []string{item.ISSN},
		VenueName:       item.PublicationTitle,
		Authors:         authors,
		Abstract:        abstract,
		Year:            year,
		CitationCount:   citations,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}

	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if articleNumber != "" {
		work.ID = "ieee:" + articleNumber
	}

	if articleNumber != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderIEEE: articleNumber,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderIEEE,
		RecordID:    record.OriginalID,
		SourceURL:   record.SourceURL,
		RetrievedAt: retrievedAt,
	}
	addProvenance(work.Provenance, "doi", work.DOI, source)
	addProvenance(work.Provenance, "title", work.Title, source)
	if len(work.Authors) > 0 {
		work.Provenance["authors"] = []domain.FieldSource{source}
	}
	addProvenance(work.Provenance, "abstract", work.Abstract, source)
	if work.Year != 0 {
		work.Provenance["year"] = []domain.FieldSource{source}
	}
	if work.CitationCount != 0 {
		work.Provenance["citation_count"] = []domain.FieldSource{source}
	}

	work.FullTextCandidates = mapFullText(pdfURL, htmlURL, isOpenAccess(accessType), rights, retrievedAt)
	return work
}

func mapAuthors(authors []ieeeAuthor) []domain.Author {
	if len(authors) == 0 {
		return nil
	}

	// Copy so we can optionally sort by author_order without mutating input.
	ordered := make([]ieeeAuthor, 0, len(authors))
	useOrder := false
	for _, a := range authors {
		if a.AuthorOrder > 0 {
			useOrder = true
		}
		ordered = append(ordered, a)
	}
	if useOrder {
		sort.SliceStable(ordered, func(i, j int) bool {
			oi, oj := ordered[i].AuthorOrder, ordered[j].AuthorOrder
			// Non-positive orders sort after positive ones, preserving relative order.
			if oi <= 0 && oj <= 0 {
				return false
			}
			if oi <= 0 {
				return false
			}
			if oj <= 0 {
				return true
			}
			return oi < oj
		})
	}

	out := make([]domain.Author, 0, len(ordered))
	for _, a := range ordered {
		given := strings.TrimSpace(a.FirstName)
		family := strings.TrimSpace(a.LastName)
		name := strings.TrimSpace(a.FullName)
		if name == "" {
			name = strings.TrimSpace(strings.Join([]string{given, family}, " "))
		}
		if name == "" && given == "" && family == "" {
			continue
		}
		out = append(out, domain.Author{
			Name:   name,
			Given:  given,
			Family: family,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mapFullText(pdfURL, htmlURL string, openAccess bool, rights domain.RightsStatus, retrievedAt time.Time) []domain.FullTextCandidate {
	// An Xplore web PDF is not an API endpoint. Never send the metadata
	// API key to the website; only the API host may use it.
	if openAccess && pdfURL != "" {
		auth := domain.AuthNone
		rights.Access = domain.AccessFreeToRead
		if u, err := url.Parse(pdfURL); err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "ieeexploreapi.ieee.org") {
			auth = domain.AuthAPIKey
			rights.Access = domain.AccessOfficialAPI
		}
		return []domain.FullTextCandidate{{
			Provider:       domain.ProviderIEEE,
			URL:            pdfURL,
			LandingPageURL: htmlURL,
			Version:        domain.VersionPublished,
			Rights:         rights,
			Auth:           auth,
			Confidence:     0.9,
			MIMEType:       "application/pdf",
		}}
	}

	// Otherwise landing-only when html_url is present.
	if htmlURL == "" {
		return nil
	}
	landingRights := domain.RightsStatus{
		Access:     domain.AccessLandingPage,
		Evidence:   "ieee html_url landing page",
		VerifiedAt: retrievedAt,
	}
	// Preserve access_type evidence when present but never claim open_license.
	if rights.Evidence != "" {
		landingRights.Evidence = rights.Evidence
	}
	return []domain.FullTextCandidate{{
		Provider:       domain.ProviderIEEE,
		LandingPageURL: htmlURL,
		Version:        domain.VersionPublished,
		Rights:         landingRights,
		Auth:           domain.AuthNone,
		Confidence:     0.6,
	}}
}

func rightsFromAccessType(accessType string, retrievedAt time.Time) domain.RightsStatus {
	if isOpenAccess(accessType) {
		return domain.RightsStatus{
			Access:     domain.AccessOfficialAPI,
			Evidence:   "ieee access_type=" + strings.TrimSpace(accessType),
			VerifiedAt: retrievedAt,
		}
	}
	return domain.RightsStatus{Access: domain.AccessUnknown}
}

func isOpenAccess(accessType string) bool {
	lower := strings.ToLower(strings.TrimSpace(accessType))
	if lower == "" {
		return false
	}
	// Match clear OA signals without inventing a license.
	if strings.Contains(lower, "open access") ||
		strings.Contains(lower, "open_access") ||
		strings.Contains(lower, "openaccess") {
		return true
	}
	// Standalone "oa" token (word-boundary-ish).
	if lower == "oa" || strings.HasPrefix(lower, "oa ") || strings.HasSuffix(lower, " oa") || strings.Contains(lower, " oa ") {
		return true
	}
	if strings.Contains(lower, "(oa)") || strings.Contains(lower, "[oa]") {
		return true
	}
	return false
}

func parseYear(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	// IEEE may return "2020" or occasionally a fuller date; take leading 4 digits.
	digits := make([]rune, 0, 4)
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
			if len(digits) == 4 {
				break
			}
		} else if len(digits) > 0 {
			break
		}
	}
	if len(digits) != 4 {
		return 0
	}
	y, err := strconv.Atoi(string(digits))
	if err != nil || y <= 0 {
		return 0
	}
	return y
}

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
