package openalex

import (
	"net/url"
	"sort"
	"strings"
	"time"

	"academic-search/internal/domain"
)

type searchResponse struct {
	Meta    searchMeta     `json:"meta"`
	Results []openalexWork `json:"results"`
}

type searchMeta struct {
	Count      int64  `json:"count"`
	NextCursor string `json:"next_cursor"`
}

type openalexWork struct {
	ID                    string               `json:"id"`
	DOI                   string               `json:"doi"`
	Title                 string               `json:"title"`
	DisplayName           string               `json:"display_name"`
	PublicationYear       int                  `json:"publication_year"`
	CitedByCount          int64                `json:"cited_by_count"`
	IDs                   openalexIDs          `json:"ids"`
	AbstractInvertedIndex map[string][]int     `json:"abstract_inverted_index"`
	Authorships           []openalexAuthorship `json:"authorships"`
	PrimaryLocation       *openalexLocation    `json:"primary_location"`
	BestOALocation        *openalexLocation    `json:"best_oa_location"`
	Locations             []openalexLocation   `json:"locations"`
	OpenAccess            openalexOpenAccess   `json:"open_access"`
}

type openalexIDs struct {
	OpenAlex string `json:"openalex"`
	DOI      string `json:"doi"`
}

type openalexAuthorship struct {
	Author openalexAuthor `json:"author"`
}

type openalexAuthor struct {
	DisplayName string `json:"display_name"`
	ORCID       string `json:"orcid"`
}

type openalexLocation struct {
	IsOA           bool            `json:"is_oa"`
	LandingPageURL string          `json:"landing_page_url"`
	PDFURL         string          `json:"pdf_url"`
	License        string          `json:"license"`
	Version        string          `json:"version"`
	Source         *openalexSource `json:"source"`
}

type openalexSource struct {
	DisplayName string   `json:"display_name"`
	ISSN        []string `json:"issn"`
}

type openalexOpenAccess struct {
	IsOA                  bool   `json:"is_oa"`
	OAStatus              string `json:"oa_status"`
	OAURL                 string `json:"oa_url"`
	AnyRepositoryFulltext bool   `json:"any_repository_fulltext"`
}

func mapWork(item openalexWork, retrievedAt time.Time) domain.Work {
	doiRaw := firstNonEmpty(item.DOI, item.IDs.DOI)
	doi, doiOK := domain.NormalizeDOI(doiRaw)
	title := firstNonEmpty(item.DisplayName, item.Title)
	authors := mapAuthors(item.Authorships)
	abstract := reconstructAbstract(item.AbstractInvertedIndex)
	openAlexID := stableOpenAlexID(item.ID, item.IDs.OpenAlex)

	sourceURL := strings.TrimSpace(item.ID)
	if sourceURL == "" && openAlexID != "" {
		sourceURL = "https://openalex.org/" + openAlexID
	}
	originalID := openAlexID
	if originalID == "" {
		originalID = firstNonEmpty(item.ID, doiRaw, sourceURL)
	}

	rights := rightsFromOpenAlex(item, retrievedAt)
	record := domain.ProviderRecord{
		Provider:    domain.ProviderOpenAlex,
		OriginalID:  originalID,
		SourceURL:   sourceURL,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		Authors:         authors,
		Abstract:        abstract,
		Year:            item.PublicationYear,
		CitationCount:   item.CitedByCount,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}

	if loc := item.PrimaryLocation; loc != nil && loc.Source != nil {
		work.VenueISSNs = loc.Source.ISSN
		work.VenueName = loc.Source.DisplayName
	}
	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if openAlexID != "" {
		work.ID = "openalex:" + openAlexID
	}

	if openAlexID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderOpenAlex: openAlexID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderOpenAlex,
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

	work.FullTextCandidates = mapFullTextCandidates(item, retrievedAt)
	return work
}

func mapAuthors(authorships []openalexAuthorship) []domain.Author {
	if len(authorships) == 0 {
		return nil
	}
	out := make([]domain.Author, 0, len(authorships))
	for _, a := range authorships {
		name := strings.TrimSpace(a.Author.DisplayName)
		orcid := normalizeORCID(a.Author.ORCID)
		if name == "" && orcid == "" {
			continue
		}
		out = append(out, domain.Author{
			Name:  name,
			ORCID: orcid,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mapFullTextCandidates(item openalexWork, retrievedAt time.Time) []domain.FullTextCandidate {
	var out []domain.FullTextCandidate
	byURL := make(map[string]int)
	add := func(loc *openalexLocation, confidence float64) {
		if loc == nil {
			return
		}
		cand, ok := candidateFromLocation(loc, confidence, retrievedAt)
		if !ok {
			return
		}
		key := firstNonEmpty(cand.URL, cand.LandingPageURL)
		if i, exists := byURL[key]; exists {
			prev := out[i]
			if (prev.Rights.Access == domain.AccessUnknown && cand.Rights.Access != domain.AccessUnknown) ||
				(cand.Confidence > prev.Confidence && cand.Rights.Access != domain.AccessUnknown) {
				out[i] = cand
			}
			return
		}
		byURL[key] = len(out)
		out = append(out, cand)
	}
	add(item.PrimaryLocation, 0.7)
	add(item.BestOALocation, 0.9)
	// The best OA location can be a publisher HTML page while another
	// location holds the only actual PDF (often an author manuscript).
	for i := range item.Locations {
		loc := &item.Locations[i]
		if loc.PDFURL != "" || loc.IsOA {
			add(loc, 0.65)
		}
	}
	if raw := strings.TrimSpace(item.OpenAccess.OAURL); raw != "" && item.OpenAccess.IsOA {
		loc := openalexLocation{LandingPageURL: raw, IsOA: true}
		if u, err := url.Parse(raw); err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".pdf") {
			loc.PDFURL, loc.LandingPageURL = raw, ""
		}
		add(&loc, 0.6)
	}
	return out
}

func candidateFromLocation(loc *openalexLocation, confidence float64, retrievedAt time.Time) (domain.FullTextCandidate, bool) {
	pdfURL := strings.TrimSpace(loc.PDFURL)
	landingURL := strings.TrimSpace(loc.LandingPageURL)
	if pdfURL == "" && landingURL == "" {
		return domain.FullTextCandidate{}, false
	}

	// Rights on one copy do not authorize a different publisher or repository.
	rights := rightsFromLicense(loc.License, loc.IsOA, retrievedAt)

	cand := domain.FullTextCandidate{
		Provider:       domain.ProviderOpenAlex,
		LandingPageURL: landingURL,
		Version:        mapVersion(loc.Version),
		Rights:         rights,
		Auth:           domain.AuthNone,
		Confidence:     confidence,
	}
	if pdfURL != "" {
		cand.URL = pdfURL
		cand.MIMEType = "application/pdf"
	} else {
		cand.ArtifactKind = domain.ArtifactLanding
	}
	return cand, true
}

func rightsFromOpenAlex(item openalexWork, retrievedAt time.Time) domain.RightsStatus {
	// Prefer license evidence from best OA, then primary location.
	for _, loc := range []*openalexLocation{item.BestOALocation, item.PrimaryLocation} {
		if loc == nil {
			continue
		}
		if lic := strings.TrimSpace(loc.License); lic != "" {
			return rightsFromLicense(lic, loc.IsOA || item.OpenAccess.IsOA, retrievedAt)
		}
	}
	if item.OpenAccess.IsOA {
		return domain.RightsStatus{
			Access:     domain.AccessFreeToRead,
			Evidence:   "openalex open_access.is_oa=true",
			VerifiedAt: retrievedAt,
		}
	}
	return domain.RightsStatus{Access: domain.AccessUnknown}
}

func rightsFromLicense(license string, isOA bool, retrievedAt time.Time) domain.RightsStatus {
	license = strings.TrimSpace(license)
	rights := domain.RightsStatus{Access: domain.AccessUnknown}
	if license != "" {
		rights.License = license
		rights.VerifiedAt = retrievedAt
		if isRecognizedOpenLicense(license) {
			rights.Access = domain.AccessOpenLicense
			return rights
		}
	}
	if isOA {
		rights.Access = domain.AccessFreeToRead
		if rights.VerifiedAt.IsZero() {
			rights.VerifiedAt = retrievedAt
		}
		if rights.Evidence == "" {
			rights.Evidence = "openalex location or open_access is_oa=true"
		}
	}
	return rights
}

func isRecognizedOpenLicense(license string) bool {
	lower := strings.ToLower(strings.TrimSpace(license))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "creativecommons.org/licenses/") ||
		strings.Contains(lower, "creativecommons.org/publicdomain/") {
		return true
	}
	// OpenAlex often returns short license tokens such as "cc-by", "cc0", "public-domain".
	switch {
	case strings.HasPrefix(lower, "cc-"),
		strings.HasPrefix(lower, "cc_"),
		lower == "cc0",
		lower == "cc0-1.0",
		strings.Contains(lower, "public-domain"),
		strings.Contains(lower, "publicdomain"),
		strings.Contains(lower, "public domain"):
		return true
	default:
		return false
	}
}

func mapVersion(raw string) domain.FullTextVersion {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "publishedversion", "published":
		return domain.VersionPublished
	case "acceptedversion", "accepted":
		return domain.VersionAccepted
	case "submittedversion", "submitted", "preprint":
		return domain.VersionPreprint
	default:
		return domain.VersionUnknown
	}
}

// reconstructAbstract rebuilds abstract text from an inverted index using
// ascending token positions. Invalid or negative positions are ignored.
func reconstructAbstract(index map[string][]int) string {
	if len(index) == 0 {
		return ""
	}
	type tokenPos struct {
		pos   int
		token string
	}
	positions := make([]tokenPos, 0)
	for token, locs := range index {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		for _, p := range locs {
			if p < 0 {
				continue
			}
			positions = append(positions, tokenPos{pos: p, token: token})
		}
	}
	if len(positions) == 0 {
		return ""
	}
	sort.SliceStable(positions, func(i, j int) bool {
		if positions[i].pos != positions[j].pos {
			return positions[i].pos < positions[j].pos
		}
		return positions[i].token < positions[j].token
	})

	parts := make([]string, 0, len(positions))
	lastPosition := -1
	for _, tp := range positions {
		if tp.pos == lastPosition {
			continue
		}
		parts = append(parts, tp.token)
		lastPosition = tp.pos
	}
	return strings.Join(parts, " ")
}

func stableOpenAlexID(id, idsOpenAlex string) string {
	candidates := []string{idsOpenAlex, id}
	for _, raw := range candidates {
		if w := extractOpenAlexWorkID(raw); w != "" {
			return w
		}
	}
	return ""
}

func extractOpenAlexWorkID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Accept bare W... or terminal path segment of a URL form.
	if i := strings.LastIndex(s, "/"); i >= 0 && i+1 < len(s) {
		s = s[i+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// OpenAlex work ids are W followed by digits (case-insensitive input).
	if len(s) < 2 {
		return ""
	}
	upper := strings.ToUpper(s)
	if upper[0] != 'W' {
		return ""
	}
	for _, r := range upper[1:] {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return upper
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
