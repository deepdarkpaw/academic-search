package opticsjournal

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider/htmlx"
)

var (
	aidFromArticles  = regexp.MustCompile(`(?i)/Articles/([^/?#]+)/`)
	aidFromPDF       = regexp.MustCompile(`(?i)/Articles/GetArticlePDF/([^/?#]+)`)
	aidFromGetPDFAlt = regexp.MustCompile(`(?i)/GetArticlePDF/([^/?#]+)`)
)

// ParseDetail maps a raw opticsjournal HTML detail page into a domain.Work.
// Meta precedence is citation → prism → dc for core bibliographic fields.
// pageURL is used for provenance, landing, and AID extraction.
func ParseDetail(data []byte, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	if htmlx.IsChallengePage(data) {
		return domain.Work{}, apperr.New(apperr.CodeBrowserVerificationRequired, "opticsjournal waf challenge")
	}

	meta, err := htmlx.ParseMetadata(data)
	if err != nil {
		// Tolerant: empty/malformed meta still yields a partial work when possible.
		return domain.Work{
			ProviderRecords: []domain.ProviderRecord{{
				Provider:    domain.ProviderOpticsJournal,
				SourceURL:   strings.TrimSpace(pageURL),
				RetrievedAt: retrievedAt,
				Rights:      domain.RightsStatus{Access: domain.AccessUnknown},
			}},
			Provenance: map[string][]domain.FieldSource{},
		}, nil
	}
	return mapDetailWork(meta, pageURL, retrievedAt)
}

// ClassifyPDFResponse inspects a PDF endpoint response and reports usability.
//
// Rules:
//   - challenge / Alibaba markers => CodeBrowserVerificationRequired
//   - non-2xx => standard provider/status mapping via CodeProviderUnavailable
//   - HTML non-challenge / missing %PDF- => CodeNotPDF
//   - valid %PDF- magic => nil
func ClassifyPDFResponse(status int, contentType string, prefix []byte) error {
	if htmlx.IsChallengePage(prefix) {
		return apperr.New(apperr.CodeBrowserVerificationRequired, "opticsjournal pdf waf challenge")
	}
	if status < 200 || status >= 300 {
		if status == http.StatusNotFound {
			return apperr.New(apperr.CodeNotFound, "opticsjournal pdf not found")
		}
		if status == http.StatusTooManyRequests {
			return apperr.New(apperr.CodeRateLimited, "opticsjournal pdf rate limited")
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return apperr.New(apperr.CodeAuthRequired, "opticsjournal pdf auth required")
		}
		return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("opticsjournal pdf upstream returned status %d", status))
	}

	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/html") || looksLikeHTML(prefix) {
		if htmlx.IsChallengePage(prefix) {
			return apperr.New(apperr.CodeBrowserVerificationRequired, "opticsjournal pdf waf challenge")
		}
		return apperr.New(apperr.CodeNotPDF, "opticsjournal pdf response is HTML")
	}
	if !hasPDFMagic(prefix) {
		return apperr.New(apperr.CodeNotPDF, "opticsjournal response is not a PDF")
	}
	return nil
}

func mapDetailWork(meta htmlx.Metadata, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	rawDOI := firstNonEmpty(
		meta.First("citation_doi"),
		stripDOIPrefix(meta.First("prism.doi")),
		stripDOIPrefix(meta.First("dc.identifier")),
	)
	doi, doiOK := domain.NormalizeDOI(rawDOI)

	title := collapseWS(firstNonEmpty(
		meta.First("citation_title"),
		meta.First("prism.title"),
		meta.First("dc.title"),
	))

	authors := mapMetaAuthors(firstNonEmptySlice(
		meta.All("citation_author"),
		meta.All("dc.creator"),
	))

	abstract := collapseWS(firstNonEmpty(
		meta.First("citation_abstract"),
		meta.First("dc.description"),
	))

	year := parseYear(firstNonEmpty(
		meta.First("citation_publication_date"),
		meta.First("prism.publicationdate"),
		meta.First("dc.date"),
	))

	// Journal is captured only for evidence; Work has no free-text venue field.
	_ = firstNonEmpty(
		meta.First("citation_journal_title"),
		meta.First("prism.publicationname"),
		meta.First("dc.source"),
	)

	pdfURL := strings.TrimSpace(meta.First("citation_pdf_url"))
	fulltextHTML := strings.TrimSpace(meta.First("citation_fulltext_html_url"))
	worldReadable := isTruthy(meta.First("citation_fulltext_world_readable"))
	rightsRaw := strings.TrimSpace(firstNonEmpty(meta.First("dc.rights"), meta.First("license"), meta.First("citation_license")))

	landing := strings.TrimSpace(pageURL)
	if landing == "" {
		landing = fulltextHTML
	}

	aid := extractAID(landing, pdfURL, fulltextHTML)
	originalID := aid
	if originalID == "" && doiOK {
		originalID = doi
	}

	rights := mapDetailRights(rightsRaw, worldReadable, pdfURL != "", retrievedAt)

	record := domain.ProviderRecord{
		Provider:    domain.ProviderOpticsJournal,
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
	} else if originalID != "" {
		work.ID = "opticsjournal:" + originalID
	}

	if aid != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderOpticsJournal: aid,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderOpticsJournal,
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

	if pdfURL != "" {
		resolved := absolutize(landing, pdfURL)
		if resolved == "" && (strings.HasPrefix(pdfURL, "http://") || strings.HasPrefix(pdfURL, "https://")) {
			resolved = pdfURL
		}
		if resolved != "" {
			// Confidence stays moderate because WAF often intercepts ordinary HTTP PDF GETs.
			work.FullTextCandidates = []domain.FullTextCandidate{{
				Provider:       domain.ProviderOpticsJournal,
				URL:            resolved,
				LandingPageURL: landing,
				Version:        domain.VersionPublished,
				Rights:         rights,
				Auth:           domain.AuthNone,
				Confidence:     0.6,
				MIMEType:       "application/pdf",
			}}
		}
	}

	return work, nil
}

// mapDetailRights:
//   - recognized CC/PD => open_license
//   - world_readable=true or PDF URL exists => free_to_read only (never open license from those alone)
//   - otherwise unknown
func mapDetailRights(rightsRaw string, worldReadable, hasPDF bool, retrievedAt time.Time) domain.RightsStatus {
	rightsRaw = strings.TrimSpace(rightsRaw)
	if isRecognizedOpenLicense(rightsRaw) {
		return domain.RightsStatus{
			Access:     domain.AccessOpenLicense,
			License:    rightsRaw,
			LicenseURL: licenseURLFrom(rightsRaw),
			Evidence:   "opticsjournal rights=" + rightsRaw,
			VerifiedAt: retrievedAt,
		}
	}
	if worldReadable || hasPDF {
		evidence := "opticsjournal free_to_read"
		if worldReadable {
			evidence = "opticsjournal citation_fulltext_world_readable=true"
		} else if hasPDF {
			evidence = "opticsjournal citation_pdf_url present"
		}
		rights := domain.RightsStatus{
			Access:     domain.AccessFreeToRead,
			Evidence:   evidence,
			VerifiedAt: retrievedAt,
		}
		if rightsRaw != "" {
			rights.License = rightsRaw
		}
		return rights
	}
	if rightsRaw != "" {
		return domain.RightsStatus{
			Access:     domain.AccessUnknown,
			License:    rightsRaw,
			Evidence:   "opticsjournal rights=" + rightsRaw,
			VerifiedAt: retrievedAt,
		}
	}
	return domain.RightsStatus{Access: domain.AccessUnknown}
}

func licenseURLFrom(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return ""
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
	compact := strings.ReplaceAll(lower, " ", "")
	compact = strings.ReplaceAll(compact, "_", "-")
	switch {
	case strings.HasPrefix(compact, "cc-"),
		strings.HasPrefix(compact, "ccby"),
		strings.HasPrefix(lower, "cc-"),
		strings.HasPrefix(lower, "cc_"),
		strings.HasPrefix(lower, "cc by"),
		strings.Contains(compact, "ccby"),
		compact == "cc0",
		compact == "cc0-1.0",
		strings.Contains(lower, "public-domain"),
		strings.Contains(lower, "publicdomain"),
		strings.Contains(lower, "public domain"):
		return true
	default:
		return false
	}
}

func extractAID(urls ...string) string {
	for _, raw := range urls {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if m := aidFromPDF.FindStringSubmatch(raw); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
		if m := aidFromGetPDFAlt.FindStringSubmatch(raw); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
		if m := aidFromArticles.FindStringSubmatch(raw); len(m) == 2 {
			seg := strings.TrimSpace(m[1])
			// Skip path segment "GetArticlePDF" if regex order fails.
			if !strings.EqualFold(seg, "GetArticlePDF") {
				return seg
			}
		}
	}
	return ""
}

func mapMetaAuthors(values []string) []domain.Author {
	if len(values) == 0 {
		return nil
	}
	out := make([]domain.Author, 0, len(values))
	for _, value := range values {
		for _, author := range splitAuthors(value) {
			out = append(out, author)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func splitAuthors(raw string) []domain.Author {
	raw = collapseWS(raw)
	if raw == "" {
		return nil
	}
	separators := func(r rune) bool {
		return r == ';' || r == '；' || r == ',' || r == '，'
	}
	parts := strings.FieldsFunc(raw, separators)
	out := make([]domain.Author, 0, len(parts))
	for _, part := range parts {
		name := collapseWS(part)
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

func stripDOIPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	for _, p := range []string{"doi:", "https://doi.org/", "http://doi.org/"} {
		if strings.HasPrefix(lower, p) {
			return strings.TrimSpace(s[len(p):])
		}
	}
	return s
}

func isTruthy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "y":
		return true
	default:
		return false
	}
}

func parseYear(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	digits := 0
	year := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			if digits > 0 {
				break
			}
			continue
		}
		year = year*10 + int(r-'0')
		digits++
		if digits == 4 {
			if year > 0 {
				return year
			}
			return 0
		}
	}
	return 0
}

func absolutize(baseURL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		// Keep absolute URLs intact; ResolveURL(ref, ".") would drop the last segment.
		return ref
	}
	resolved, err := htmlx.ResolveURL(baseURL, ref)
	if err != nil {
		return ""
	}
	return resolved
}

func hasPDFMagic(prefix []byte) bool {
	trim := bytes.TrimLeft(prefix, "\r\n\t\x00 ")
	return bytes.HasPrefix(trim, []byte("%PDF-"))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptySlice(candidates ...[]string) []string {
	for _, c := range candidates {
		if len(c) > 0 {
			return c
		}
	}
	return nil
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

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
