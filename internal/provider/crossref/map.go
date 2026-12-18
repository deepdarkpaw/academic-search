package crossref

import (
	"net/url"
	"strings"
	"time"

	"academic-search/internal/domain"
)

type searchResponse struct {
	Message searchMessage `json:"message"`
}

type searchMessage struct {
	Total      int64          `json:"total-results"`
	NextCursor string         `json:"next-cursor"`
	Items      []crossrefWork `json:"items"`
}

type detailResponse struct {
	Message crossrefWork `json:"message"`
}

type crossrefWork struct {
	DOI                 string            `json:"DOI"`
	ISSNs               []string          `json:"ISSN"`
	ContainerTitle      []string          `json:"container-title"`
	URL                 string            `json:"URL"`
	Title               []string          `json:"title"`
	Author              []crossrefAuthor  `json:"author"`
	Abstract            string            `json:"abstract"`
	PublishedPrint      crossrefDate      `json:"published-print"`
	PublishedOnline     crossrefDate      `json:"published-online"`
	Issued              crossrefDate      `json:"issued"`
	IsReferencedByCount int64             `json:"is-referenced-by-count"`
	Link                []crossrefLink    `json:"link"`
	License             []crossrefLicense `json:"license"`
	Resource            struct {
		Primary struct {
			URL string `json:"URL"`
		} `json:"primary"`
	} `json:"resource"`
}

type crossrefAuthor struct {
	Given  string `json:"given"`
	Family string `json:"family"`
	Name   string `json:"name"`
	ORCID  string `json:"ORCID"`
}

type crossrefDate struct {
	DateParts [][]int `json:"date-parts"`
}

type crossrefLink struct {
	URL                 string `json:"URL"`
	ContentType         string `json:"content-type"`
	IntendedApplication string `json:"intended-application"`
}

type crossrefLicense struct {
	URL string `json:"URL"`
}

func mapWork(item crossrefWork, retrievedAt time.Time) domain.Work {
	doi, doiOK := domain.NormalizeDOI(item.DOI)
	title := firstNonEmpty(item.Title)
	authors := mapAuthors(item.Author)
	abstract := strings.TrimSpace(item.Abstract)
	year := earliestYear(item.PublishedPrint, item.PublishedOnline, item.Issued)
	licenseURL := firstLicenseURL(item.License)

	originalID := strings.TrimSpace(item.DOI)
	if originalID == "" {
		originalID = strings.TrimSpace(item.URL)
	}
	sourceURL := strings.TrimSpace(item.URL)
	if sourceURL == "" && doiOK {
		sourceURL = "https://doi.org/" + doi
	}

	rights := rightsFromLicenseURL(licenseURL, retrievedAt)

	record := domain.ProviderRecord{
		Provider:    domain.ProviderCrossref,
		OriginalID:  originalID,
		SourceURL:   sourceURL,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		VenueISSNs:      item.ISSNs,
		VenueName:       firstNonEmpty(item.ContainerTitle),
		Authors:         authors,
		Abstract:        abstract,
		Year:            year,
		CitationCount:   item.IsReferencedByCount,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}
	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCrossref: doi,
		}
	} else if originalID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCrossref: originalID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderCrossref,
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

	landing := strings.TrimSpace(item.Resource.Primary.URL)
	if landing == "" {
		landing = sourceURL
	}
	work.FullTextCandidates = mapFullText(item.Link, licenseURL, landing, retrievedAt)
	if len(work.FullTextCandidates) == 0 && landing != "" {
		work.FullTextCandidates = []domain.FullTextCandidate{{
			Provider: domain.ProviderCrossref, LandingPageURL: landing, ArtifactKind: domain.ArtifactLanding,
			Version: domain.VersionPublished, Rights: rights, Auth: domain.AuthNone, Confidence: 0.5,
		}}
	}
	return work
}

func mapAuthors(authors []crossrefAuthor) []domain.Author {
	if len(authors) == 0 {
		return nil
	}
	out := make([]domain.Author, 0, len(authors))
	for _, a := range authors {
		given := strings.TrimSpace(a.Given)
		family := strings.TrimSpace(a.Family)
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = strings.TrimSpace(strings.Join([]string{given, family}, " "))
		}
		orcid := normalizeORCID(a.ORCID)
		if name == "" && given == "" && family == "" && orcid == "" {
			continue
		}
		out = append(out, domain.Author{
			Name:   name,
			Given:  given,
			Family: family,
			ORCID:  orcid,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mapFullText(links []crossrefLink, licenseURL, landingURL string, retrievedAt time.Time) []domain.FullTextCandidate {
	if len(links) == 0 {
		return nil
	}
	out := make([]domain.FullTextCandidate, 0, len(links))
	for _, link := range links {
		if strings.EqualFold(strings.TrimSpace(link.IntendedApplication), "similarity-checking") {
			continue
		}
		contentType := strings.TrimSpace(link.ContentType)
		if !strings.Contains(strings.ToLower(contentType), "pdf") {
			continue
		}
		url := strings.TrimSpace(link.URL)
		if url == "" {
			continue
		}
		rights := rightsFromLicenseURL(licenseURL, retrievedAt)
		out = append(out, domain.FullTextCandidate{
			Provider:       domain.ProviderCrossref,
			URL:            url,
			LandingPageURL: landingURL,
			Version:        domain.VersionUnknown,
			Rights:         rights,
			Auth:           domain.AuthNone,
			Confidence:     0.5,
			MIMEType:       contentType,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func earliestYear(dates ...crossrefDate) int {
	min := 0
	for _, d := range dates {
		y := yearFromDate(d)
		if y <= 0 {
			continue
		}
		if min == 0 || y < min {
			min = y
		}
	}
	return min
}

func yearFromDate(d crossrefDate) int {
	if len(d.DateParts) == 0 || len(d.DateParts[0]) == 0 {
		return 0
	}
	return d.DateParts[0][0]
}

func firstNonEmpty(values []string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstLicenseURL(licenses []crossrefLicense) string {
	var first string
	for _, lic := range licenses {
		u := strings.TrimSpace(lic.URL)
		if first == "" {
			first = u
		}
		if rightsFromLicenseURL(u, time.Time{}).Access != domain.AccessUnknown {
			return u
		}
	}
	return first
}

func rightsFromLicenseURL(licenseURL string, retrievedAt time.Time) domain.RightsStatus {
	rights := domain.RightsStatus{Access: domain.AccessUnknown}
	licenseURL = strings.TrimSpace(licenseURL)
	if licenseURL == "" {
		return rights
	}
	rights.LicenseURL = licenseURL
	rights.VerifiedAt = retrievedAt
	u, err := url.Parse(strings.ToLower(licenseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return rights
	}
	switch u.Hostname() {
	case "creativecommons.org", "www.creativecommons.org":
		if strings.HasPrefix(u.Path, "/licenses/") || strings.HasPrefix(u.Path, "/publicdomain/") {
			rights.Access = domain.AccessOpenLicense
		}
	case "doi.org", "dx.doi.org":
		if u.Path == "/10.1364/oa_license_v1" {
			rights.Access = domain.AccessFreeToRead
			rights.Evidence = "Optica OA license"
		}
	}
	return rights
}

func normalizeORCID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	prefixes := []string{
		"https://orcid.org/",
		"http://orcid.org/",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return strings.TrimSpace(s[len(p):])
		}
	}
	return s
}

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
