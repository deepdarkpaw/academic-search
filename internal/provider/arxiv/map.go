package arxiv

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/domain"
)

var (
	// modern: NNNN.NNNNN[vN]  (4+ digits, '.', 4-5 digits, optional version)
	modernArXivID = regexp.MustCompile(`(?i)^(\d{4}\.\d{4,5})(v\d+)?$`)
	// legacy: archive/YYMMNNN[vN]  (archive may contain '.' e.g. math.GT)
	legacyArXivID = regexp.MustCompile(`(?i)^([a-z-]+(?:\.[a-z-]+)?/\d{7})(v\d+)?$`)
)

// Atom feed types. Field names match arXiv Atom + OpenSearch + arXiv extensions.
type atomFeed struct {
	XMLName      struct{}    `xml:"feed"`
	TotalResults int         `xml:"totalResults"`
	Entries      []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID         string       `xml:"id"`
	Title      string       `xml:"title"`
	Summary    string       `xml:"summary"`
	Published  string       `xml:"published"`
	Updated    string       `xml:"updated"`
	Authors    []atomAuthor `xml:"author"`
	Links      []atomLink   `xml:"link"`
	DOI        string       `xml:"doi"`
	JournalRef string       `xml:"journal_ref"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomLink struct {
	Href  string `xml:"href,attr"`
	Rel   string `xml:"rel,attr"`
	Type  string `xml:"type,attr"`
	Title string `xml:"title,attr"`
}

func mapWork(entry atomEntry, retrievedAt time.Time) domain.Work {
	title := collapseWS(entry.Title)
	abstract := collapseWS(entry.Summary)
	authors := mapAuthors(entry.Authors)
	arxivID := extractArXivIDFromEntryID(entry.ID)
	doi, doiOK := domain.NormalizeDOI(entry.DOI)
	year := yearFromAtomDate(entry.Published)
	if year == 0 {
		year = yearFromAtomDate(entry.Updated)
	}

	landing := strings.TrimSpace(entry.ID)
	if landing == "" && arxivID != "" {
		landing = "https://arxiv.org/abs/" + arxivID
	}
	originalID := arxivID
	if originalID == "" {
		originalID = firstNonEmpty(landing, doi)
	}

	rights := domain.RightsStatus{
		Access:     domain.AccessFreeToRead,
		Evidence:   "official arXiv record",
		VerifiedAt: retrievedAt,
	}
	record := domain.ProviderRecord{
		Provider:    domain.ProviderArXiv,
		OriginalID:  originalID,
		SourceURL:   landing,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		Authors:         authors,
		Abstract:        abstract,
		Year:            year,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}

	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if arxivID != "" {
		work.ID = "arxiv:" + arxivID
	}

	if arxivID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderArXiv: arxivID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderArXiv,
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

	if cand, ok := mapPDFCandidate(entry.Links, landing, rights); ok {
		work.FullTextCandidates = []domain.FullTextCandidate{cand}
	}
	return work
}

func mapAuthors(authors []atomAuthor) []domain.Author {
	if len(authors) == 0 {
		return nil
	}
	out := make([]domain.Author, 0, len(authors))
	for _, a := range authors {
		name := collapseWS(a.Name)
		if name == "" {
			continue
		}
		out = append(out, domain.Author{Name: name})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mapPDFCandidate(links []atomLink, landing string, rights domain.RightsStatus) (domain.FullTextCandidate, bool) {
	for _, link := range links {
		href := strings.TrimSpace(link.Href)
		if href == "" {
			continue
		}
		if !isOfficialPDFLink(link) {
			continue
		}
		if strings.HasPrefix(href, "http://arxiv.org/") {
			href = "https://" + strings.TrimPrefix(href, "http://")
		}
		return domain.FullTextCandidate{
			Provider:       domain.ProviderArXiv,
			URL:            href,
			LandingPageURL: landing,
			Version:        domain.VersionPreprint,
			Rights:         rights,
			Auth:           domain.AuthNone,
			Confidence:     0.95,
			MIMEType:       "application/pdf",
		}, true
	}
	return domain.FullTextCandidate{}, false
}

func isOfficialPDFLink(link atomLink) bool {
	typ := strings.ToLower(strings.TrimSpace(link.Type))
	if typ == "application/pdf" {
		return true
	}
	title := strings.ToLower(strings.TrimSpace(link.Title))
	return title == "pdf"
}

// normalizeArXivID validates modern and legacy identifiers and strips
// arXiv: / abs URL wrappers. Version suffixes are preserved when present.
func normalizeArXivID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}

	// URL forms: https://arxiv.org/abs/ID or /pdf/ID(.pdf)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		p := strings.Trim(u.Path, "/")
		// expect abs/ID or pdf/ID
		parts := strings.Split(p, "/")
		if len(parts) >= 2 {
			switch strings.ToLower(parts[0]) {
			case "abs", "pdf", "html":
				// modern: abs/NNNN.NNNNN
				// legacy: abs/archive/YYMMNNN
				rest := strings.Join(parts[1:], "/")
				rest = strings.TrimSuffix(rest, ".pdf")
				s = rest
			default:
				// fall through: use last path segment(s)
				s = path.Base(p)
				s = strings.TrimSuffix(s, ".pdf")
			}
		} else {
			s = path.Base(p)
			s = strings.TrimSuffix(s, ".pdf")
		}
	}

	s = strings.TrimSpace(s)
	// Strip arXiv: prefix (case-insensitive).
	if len(s) >= 6 && strings.EqualFold(s[:6], "arxiv:") {
		s = strings.TrimSpace(s[6:])
	}
	// Strip leading /abs/ path fragment if still present.
	if idx := strings.Index(strings.ToLower(s), "/abs/"); idx >= 0 {
		s = s[idx+len("/abs/"):]
	}
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}

	if m := modernArXivID.FindStringSubmatch(s); m != nil {
		// Keep original digit casing (digits only) and version as matched.
		id := m[1]
		if m[2] != "" {
			id += strings.ToLower(m[2])
		}
		return id, true
	}
	if m := legacyArXivID.FindStringSubmatch(s); m != nil {
		// Preserve archive casing as lowercase (arXiv IDs are case-insensitive archive names).
		base := strings.ToLower(m[1])
		if m[2] != "" {
			base += strings.ToLower(m[2])
		}
		return base, true
	}
	return "", false
}

func extractArXivIDFromEntryID(entryID string) string {
	s := strings.TrimSpace(entryID)
	if s == "" {
		return ""
	}
	// Typical: http://arxiv.org/abs/1234.56789v1
	if id, ok := normalizeArXivID(s); ok {
		return id
	}
	// Fallback: take last path segment(s) after /abs/
	lower := strings.ToLower(s)
	if i := strings.Index(lower, "/abs/"); i >= 0 {
		if id, ok := normalizeArXivID(s[i+len("/abs/"):]); ok {
			return id
		}
	}
	return ""
}

func yearFromAtomDate(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	// Atom dates are typically RFC3339.
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Year()
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Year()
	}
	// Prefix YYYY
	if len(s) >= 4 {
		y := 0
		for i := 0; i < 4; i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0
			}
			y = y*10 + int(s[i]-'0')
		}
		if y > 0 {
			return y
		}
	}
	return 0
}

func collapseWS(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return b.String()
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
