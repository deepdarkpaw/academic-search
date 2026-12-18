package optica

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/htmlx"
)

// Wire types for the unofficial Optica search JSON response.
type searchResponse struct {
	Response searchResponseBody `json:"response"`
}

type searchResponseBody struct {
	Total      int            `json:"total"`
	Start      int            `json:"start"`
	PageLength int            `json:"page-length"`
	Result     []searchResult `json:"result"`
}

type searchResult struct {
	Data searchResultData `json:"data"`
}

type searchResultData struct {
	Title     string      `json:"title"`
	Author    string      `json:"author"`
	Name      string      `json:"name"`
	DOI       string      `json:"doi"`
	Access    string      `json:"access"`
	ImgURI    string      `json:"imgUri"`
	Path      string      `json:"path"`
	HasPDF    boolish     `json:"has-pdf"`
	HasHTML   boolish     `json:"has-html"`
	Abstracts string      `json:"abstracts"`
	Years     string      `json:"years"`
	Citations json.Number `json:"citations"`
}

// boolish accepts JSON booleans and common string/number forms used by site JSON.
type boolish bool

func (b *boolish) UnmarshalJSON(data []byte) error {
	trim := bytes.TrimSpace(data)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		*b = false
		return nil
	}
	var asBool bool
	if err := json.Unmarshal(trim, &asBool); err == nil {
		*b = boolish(asBool)
		return nil
	}
	var asString string
	if err := json.Unmarshal(trim, &asString); err == nil {
		switch strings.ToLower(strings.TrimSpace(asString)) {
		case "1", "true", "yes", "y":
			*b = true
		default:
			*b = false
		}
		return nil
	}
	var asNumber json.Number
	if err := json.Unmarshal(trim, &asNumber); err == nil {
		n, err := asNumber.Int64()
		if err != nil {
			*b = false
			return nil
		}
		*b = n != 0
		return nil
	}
	*b = false
	return nil
}

// ISSN -> Optica journal-code map (print/electronic variants share one code).
var issnToJournalCode = map[string]string{
	// Optics Letters
	"0146-9592": "optics-letters",
	"1539-4794": "optics-letters",
	// Optics Express
	"1094-4087": "optics-express",
	// Photonics Research
	"2327-9125": "photonics-research",
	// Applied Optics (current + legacy)
	"1559-128X": "applied-optics",
	"2155-3165": "applied-optics",
	"0003-6935": "applied-optics",
	"1539-4522": "applied-optics",
	// Codes from /search_data.cfm?type=journal.
	"2334-2536": "optica",
	"1084-7529": "josaa",
	"1520-8532": "josaa",
	"0740-3232": "josaa",
	"0740-3224": "josab",
	"1520-8540": "josab",
	"1671-7694": "chinese-optics-letters",
	"1943-8206": "aop",
	"2156-7085": "biomedical-optics-express",
	"2159-3930": "optical-materials-express",
	"0733-8724": "jlt",
	"1558-2213": "jlt",
}

func journalCodeForISSN(issn string) (string, bool) {
	code, ok := issnToJournalCode[issn]
	return code, ok
}

// ParseSearch maps a raw Optica search JSON body into a provider SearchPage.
// baseURL is used to absolutize landing and candidate URLs.
// Exported so fixture-based contracts can exercise mapping without HTTP.
func ParseSearch(data []byte, baseURL string, retrievedAt time.Time) (provider.SearchPage, error) {
	if looksLikeHTML(data) {
		if htmlx.IsChallengePage(data) {
			return provider.SearchPage{}, apperr.New(apperr.CodeCaptcha, "optica captcha challenge")
		}
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "optica returned HTML instead of search JSON")
	}

	var payload searchResponse
	if err := decodeStrictJSON(data, &payload); err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "optica search decode", err)
	}

	works := make([]domain.Work, 0, len(payload.Response.Result))
	for _, item := range payload.Response.Result {
		works = append(works, mapWork(item.Data, baseURL, retrievedAt))
	}

	nextCursor := ""
	start := payload.Response.Start
	pageLen := payload.Response.PageLength
	total := payload.Response.Total
	// NextCursor = start + page-length only when still below total.
	if pageLen > 0 && start+pageLen < total {
		nextCursor = strconv.Itoa(start + pageLen)
	}

	return provider.SearchPage{
		Works:      works,
		NextCursor: nextCursor,
	}, nil
}

// ClassifyPDFResponse inspects a viewmedia-style response and reports whether
// the body is a usable PDF. Candidate discovery does not prove PDF availability.
//
// Rules:
//   - HTTP 202 or challenge HTML => CodeCaptcha
//   - non-2xx => CodeProviderUnavailable
//   - challenge markers / HTML / missing %PDF- prefix => CodeNotPDF or CodeCaptcha
//   - valid PDF magic => nil
func ClassifyPDFResponse(status int, contentType string, prefix []byte) error {
	if status == http.StatusAccepted || htmlx.IsChallengePage(prefix) {
		return apperr.New(apperr.CodeCaptcha, "optica pdf captcha challenge")
	}
	if status < 200 || status >= 300 {
		return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("optica pdf upstream returned status %d", status))
	}

	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/html") || looksLikeHTML(prefix) {
		if htmlx.IsChallengePage(prefix) {
			return apperr.New(apperr.CodeCaptcha, "optica pdf captcha challenge")
		}
		return apperr.New(apperr.CodeNotPDF, "optica pdf response is HTML")
	}
	if !hasPDFMagic(prefix) {
		if htmlx.IsChallengePage(prefix) {
			return apperr.New(apperr.CodeCaptcha, "optica pdf captcha challenge")
		}
		return apperr.New(apperr.CodeNotPDF, "optica response is not a PDF")
	}
	// Content-Type may still be wrong; magic is authoritative once present.
	return nil
}

func mapWork(data searchResultData, baseURL string, retrievedAt time.Time) domain.Work {
	title := collapseWS(data.Title)
	abstract := collapseWS(data.Abstracts)
	authors := mapAuthors(data.Author)
	doi, doiOK := domain.NormalizeDOI(data.DOI)
	year := parseYear(data.Years)
	citations := parseCitations(data.Citations)

	imgURI := strings.TrimSpace(data.ImgURI)
	path := strings.TrimSpace(data.Path)
	externalID := firstNonEmpty(imgURI, path)

	landing := absolutize(baseURL, path)
	if landing == "" && imgURI != "" {
		// Fallback landing when path is empty but imgUri is known.
		landing = absolutize(baseURL, "/"+url.PathEscape(imgURI))
	}

	rights := mapRights(data.Access, retrievedAt)
	originalID := externalID
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderOptica,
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
		CitationCount:   citations,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}

	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if externalID != "" {
		work.ID = "optica:" + externalID
	}

	if externalID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderOptica: externalID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderOptica,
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

	journalCode := journalCodeFromResult(data.Name, path)
	work.VenueID = venueIDForJournalCode(journalCode)
	addProvenance(work.Provenance, "venue_id", work.VenueID, source)
	if bool(data.HasPDF) && imgURI != "" && journalCode != "" {
		if cand, ok := mapPDFCandidate(baseURL, journalCode, imgURI, landing, rights); ok {
			work.FullTextCandidates = []domain.FullTextCandidate{cand}
		}
	}
	return work
}

func mapPDFCandidate(baseURL, journalCode, imgURI, landing string, rights domain.RightsStatus) (domain.FullTextCandidate, bool) {
	// /{journal-code}/viewmedia.cfm?URI={query-escaped imgUri}&seq=0
	rel := "/" + strings.Trim(journalCode, "/") + "/viewmedia.cfm?URI=" + url.QueryEscape(imgURI) + "&seq=0"
	pdfURL := absolutize(baseURL, rel)
	if pdfURL == "" {
		return domain.FullTextCandidate{}, false
	}
	return domain.FullTextCandidate{
		Provider:       domain.ProviderOptica,
		URL:            pdfURL,
		LandingPageURL: landing,
		Version:        domain.VersionPublished,
		Rights:         rights,
		Auth:           domain.AuthNone,
		Confidence:     0.7,
		MIMEType:       "application/pdf",
	}, true
}

func mapRights(access string, retrievedAt time.Time) domain.RightsStatus {
	// Only clearly open/oa access becomes free_to_read; never invent open_license.
	switch strings.ToLower(strings.TrimSpace(access)) {
	case "open", "oa":
		return domain.RightsStatus{
			Access:     domain.AccessFreeToRead,
			Evidence:   "optica access=" + strings.TrimSpace(access),
			VerifiedAt: retrievedAt,
		}
	default:
		return domain.RightsStatus{
			Access:     domain.AccessUnknown,
			Evidence:   "optica access=" + strings.TrimSpace(access),
			VerifiedAt: retrievedAt,
		}
	}
}

func mapAuthors(raw string) []domain.Author {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ";")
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

func journalCodeFromResult(name, path string) string {
	// Prefer short path prefixes used on opg.optica.org (e.g. /ol/abstract.cfm).
	p := strings.ToLower(strings.TrimSpace(path))
	if parsed, err := url.Parse(p); err == nil {
		p = parsed.Path
	}
	if strings.HasPrefix(p, "/") {
		seg := strings.TrimPrefix(p, "/")
		if i := strings.IndexByte(seg, '/'); i >= 0 {
			seg = seg[:i]
		}
		switch seg {
		case "ol", "optics-letters":
			return "optics-letters"
		case "oe", "optics-express":
			return "optics-express"
		case "prj", "photonics-research":
			return "photonics-research"
		case "ao", "applied-optics":
			return "applied-optics"
		case "boe", "biomedical-optics-express":
			return "biomedical-optics-express"
		case "ome", "optical-materials-express":
			return "optical-materials-express"
		case "aop", "jlt", "josaa", "josab", "optica":
			return seg
		case "col", "chinese-optics-letters":
			return "chinese-optics-letters"
		}
	}

	n := strings.ToLower(collapseWS(name))
	switch {
	case strings.Contains(n, "chinese optics letters"):
		return "chinese-optics-letters"
	case strings.Contains(n, "journal of the optical society of america a"), n == "josa a", n == "josaa":
		return "josaa"
	case strings.Contains(n, "journal of the optical society of america b"), n == "josa b", n == "josab":
		return "josab"
	case n == "optica":
		return "optica"
	case strings.Contains(n, "optics letters"):
		return "optics-letters"
	case strings.Contains(n, "advances in optics and photonics"), n == "aop":
		return "aop"
	case strings.Contains(n, "journal of lightwave technology"), n == "jlt":
		return "jlt"
	case strings.Contains(n, "optical materials express"), n == "ome":
		return "optical-materials-express"
	case strings.Contains(n, "biomedical optics express"), n == "boe":
		return "biomedical-optics-express"
	case strings.Contains(n, "optics express"):
		return "optics-express"
	case strings.Contains(n, "photonics research"):
		return "photonics-research"
	case strings.Contains(n, "applied optics"):
		return "applied-optics"
	default:
		return ""
	}
}

func venueIDForJournalCode(code string) string {
	switch code {
	case "josaa":
		return "josa-a"
	case "josab":
		return "josa-b"
	case "aop":
		return "advances-in-optics-and-photonics"
	case "jlt":
		return "journal-of-lightwave-technology"
	default:
		return code
	}
}

func parseYear(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	// Accept leading YYYY even if extra text is present.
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

func parseCitations(n json.Number) int64 {
	if n == "" {
		return 0
	}
	v, err := n.Int64()
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func absolutize(baseURL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	// If already absolute, validate and return.
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		if resolved, err := htmlx.ResolveURL(ref, "."); err == nil {
			return resolved
		}
		return ref
	}
	resolved, err := htmlx.ResolveURL(baseURL, ref)
	if err != nil {
		return ""
	}
	return resolved
}

func decodeStrictJSON(data []byte, output any) error {
	if int64(len(data)) > maxResponseBytes {
		return fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode provider response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode provider response: trailing JSON value")
		}
		return fmt.Errorf("decode provider response: %w", err)
	}
	return nil
}

func hasPDFMagic(prefix []byte) bool {
	// PDF files start with %PDF- (ISO 32000).
	trim := bytes.TrimLeft(prefix, "\r\n\t\x00 ")
	return bytes.HasPrefix(trim, []byte("%PDF-"))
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
