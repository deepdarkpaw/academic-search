package hplpb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

// Wire types for HPLPB search JSON (often served as text/plain).
type searchResponse struct {
	Result string     `json:"result"`
	Data   searchData `json:"data"`
}

type searchData struct {
	PagerFilter pagerFilter `json:"pagerFilter"`
}

type pagerFilter struct {
	CurrentPage int            `json:"currentpage"`
	MaxResult   int            `json:"maxresult"`
	TotalPage   int            `json:"totalpage"`
	TotalRecord int            `json:"totalrecord"`
	Records     []searchRecord `json:"records"`
}

type searchRecord struct {
	ID              string          `json:"id"`
	DOI             string          `json:"doi"`
	TitleCn         string          `json:"titleCn"`
	TitleEn         string          `json:"titleEn"`
	AuthorNameCn    string          `json:"authorNameCn"`
	AuthorNameEn    string          `json:"authorNameEn"`
	Year            string          `json:"year"`
	AbstractinfoCn  string          `json:"abstractinfoCn"`
	AbstractinfoEn  string          `json:"abstractinfoEn"`
	PDFAccess       boolish         `json:"pdfAccess"`
	ArticleBusiness articleBusiness `json:"articleBusiness"`
}

type articleBusiness struct {
	PDFFileName    string `json:"pdfFileName"`
	PDFFileSizeInt int64  `json:"pdfFileSizeInt"`
	PDFDownCount   int64  `json:"pdfDownCount"`
}

type checkPDFResponse struct {
	Result flexibleBool `json:"result"`
	Access flexibleBool `json:"access"`
	DOI    string       `json:"doi"`
	Code   string       `json:"code"`
}

// boolish accepts JSON booleans and common string/number forms.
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

// flexibleBool accepts bool or string result/access fields from check PDF.
type flexibleBool bool

func (b *flexibleBool) UnmarshalJSON(data []byte) error {
	var v boolish
	if err := v.UnmarshalJSON(data); err != nil {
		return err
	}
	*b = flexibleBool(v)
	return nil
}

// ParseSearch maps a raw HPLPB search JSON body into a provider SearchPage.
// baseURL is used to absolutize landing and candidate URLs.
// Exported so fixture-based contracts can exercise mapping without HTTP.
func ParseSearch(data []byte, baseURL string, retrievedAt time.Time) (provider.SearchPage, error) {
	if looksLikeHTML(data) {
		if htmlx.IsChallengePage(data) {
			return provider.SearchPage{}, apperr.New(apperr.CodeCaptcha, "hplpb captcha challenge")
		}
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "hplpb returned HTML instead of search JSON")
	}

	var payload searchResponse
	if err := decodeStrictJSON(data, &payload); err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb search decode", err)
	}

	works := make([]domain.Work, 0, len(payload.Data.PagerFilter.Records))
	for _, item := range payload.Data.PagerFilter.Records {
		works = append(works, mapSearchWork(item, baseURL, retrievedAt))
	}

	nextCursor := ""
	current := payload.Data.PagerFilter.CurrentPage
	total := payload.Data.PagerFilter.TotalPage
	if current > 0 && total > 0 && current < total {
		nextCursor = strconv.Itoa(current + 1)
	}

	return provider.SearchPage{
		Works:      works,
		NextCursor: nextCursor,
	}, nil
}

// ParseDetail maps a raw HPLPB HTML detail page into a domain.Work.
// pageURL is the landing page used for provenance and candidate landing.
func ParseDetail(data []byte, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	if htmlx.IsChallengePage(data) {
		return domain.Work{}, apperr.New(apperr.CodeCaptcha, "hplpb captcha challenge")
	}

	meta, err := htmlx.ParseMetadata(data)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "hplpb detail parse", err)
	}

	return mapDetailWork(meta, pageURL, retrievedAt)
}

func mapSearchWork(rec searchRecord, baseURL string, retrievedAt time.Time) domain.Work {
	title := preferLocale(rec.TitleCn, rec.TitleEn)
	abstract := preferLocale(rec.AbstractinfoCn, rec.AbstractinfoEn)
	authors := mapAuthors(preferLocale(rec.AuthorNameCn, rec.AuthorNameEn))
	year := parseYear(rec.Year)
	doi, doiOK := domain.NormalizeDOI(rec.DOI)
	externalID := strings.TrimSpace(rec.ID)

	landing := ""
	if doiOK {
		landing = absolutize(baseURL, detailPathPrefix+url.PathEscape(doi))
	}

	// Search path never invents open_license; pdfAccess only yields free_to_read.
	rights := domain.RightsStatus{Access: domain.AccessUnknown}
	if bool(rec.PDFAccess) {
		rights = domain.RightsStatus{
			Access:     domain.AccessFreeToRead,
			Evidence:   "hplpb pdfAccess=true",
			VerifiedAt: retrievedAt,
		}
	}

	originalID := externalID
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderHPLPB,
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
	} else if externalID != "" {
		work.ID = "hplpb:" + externalID
	}

	if externalID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderHPLPB: externalID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderHPLPB,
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

	if bool(rec.PDFAccess) && doiOK {
		if cand, ok := mapPreviewCandidate(baseURL, doi, landing, rights, 0.85); ok {
			work.FullTextCandidates = []domain.FullTextCandidate{cand}
		}
	}
	return work
}

func mapDetailWork(meta htmlx.Metadata, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	rawDOI := meta.First("citation_doi")
	doi, doiOK := domain.NormalizeDOI(rawDOI)
	citationID := strings.TrimSpace(meta.First("citation_id"))
	title := collapseWS(stripHL(meta.First("citation_title")))
	abstract := collapseWS(stripHL(meta.First("dc.description")))
	authors := mapMetaAuthors(meta.All("citation_author"))
	year := parseYearFromPagesOrMeta(meta)
	pdfURL := strings.TrimSpace(meta.First("citation_pdf_url"))
	rightsRaw := strings.TrimSpace(meta.First("dc.rights"))

	rights := mapDetailRights(rightsRaw, pdfURL != "", retrievedAt)

	landing := strings.TrimSpace(pageURL)
	if landing == "" && doiOK {
		landing = absolutize("https://www.hplpb.com.cn", detailPathPrefix+url.PathEscape(doi))
	}

	originalID := citationID
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderHPLPB,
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
	} else if citationID != "" {
		work.ID = "hplpb:" + citationID
	}

	if citationID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderHPLPB: citationID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderHPLPB,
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
		resolved, err := htmlx.ResolveURL(landing, pdfURL)
		if err != nil {
			// Fall back to absolute pdf URL when already absolute.
			if strings.HasPrefix(pdfURL, "http://") || strings.HasPrefix(pdfURL, "https://") {
				resolved = pdfURL
			} else {
				resolved = ""
			}
		}
		if resolved != "" {
			work.FullTextCandidates = []domain.FullTextCandidate{{
				Provider:       domain.ProviderHPLPB,
				URL:            resolved,
				LandingPageURL: landing,
				Version:        domain.VersionPublished,
				Rights:         rights,
				Auth:           domain.AuthNone,
				Confidence:     0.95,
				MIMEType:       "application/pdf",
			}}
		}
	}

	return work, nil
}

func mapDetailRights(rightsRaw string, hasPDF bool, retrievedAt time.Time) domain.RightsStatus {
	rightsRaw = strings.TrimSpace(rightsRaw)
	if rightsRaw == "" {
		return domain.RightsStatus{Access: domain.AccessUnknown}
	}
	rights := domain.RightsStatus{
		License:    rightsRaw,
		Evidence:   "hplpb dc.rights=" + rightsRaw,
		VerifiedAt: retrievedAt,
	}
	if isRecognizedOpenLicense(rightsRaw) {
		rights.Access = domain.AccessOpenLicense
		return rights
	}
	// Non-empty rights evidence remains free_to_read only when a PDF URL exists.
	if hasPDF {
		rights.Access = domain.AccessFreeToRead
		return rights
	}
	rights.Access = domain.AccessUnknown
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
	// Compact tokens and common textual forms such as "CC BY 3.0".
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

func mapPreviewCandidate(baseURL, doi, landing string, rights domain.RightsStatus, confidence float64) (domain.FullTextCandidate, bool) {
	rel := "/cn/article/pdf/preview/" + url.PathEscape(doi) + ".pdf"
	pdfURL := absolutize(baseURL, rel)
	if pdfURL == "" {
		return domain.FullTextCandidate{}, false
	}
	return domain.FullTextCandidate{
		Provider:       domain.ProviderHPLPB,
		URL:            pdfURL,
		LandingPageURL: landing,
		Version:        domain.VersionPublished,
		Rights:         rights,
		Auth:           domain.AuthNone,
		Confidence:     confidence,
		MIMEType:       "application/pdf",
	}, true
}

func mapAuthors(raw string) []domain.Author {
	raw = collapseWS(stripHL(raw))
	if raw == "" {
		return nil
	}
	// Authors may be semicolon or comma separated.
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

func mapMetaAuthors(values []string) []domain.Author {
	if len(values) == 0 {
		return nil
	}
	out := make([]domain.Author, 0, len(values))
	for _, value := range values {
		// Some pages put multiple authors in one meta tag.
		for _, author := range mapAuthors(value) {
			out = append(out, author)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func preferLocale(cn, en string) string {
	cn = collapseWS(stripHL(cn))
	if cn != "" {
		return cn
	}
	return collapseWS(stripHL(en))
}

func stripHL(s string) string {
	if s == "" {
		return ""
	}
	// Safe removal of documented highlight markup only.
	s = strings.ReplaceAll(s, "<hl>", "")
	s = strings.ReplaceAll(s, "</hl>", "")
	s = strings.ReplaceAll(s, "<HL>", "")
	s = strings.ReplaceAll(s, "</HL>", "")
	return s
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

func parseYearFromPagesOrMeta(meta htmlx.Metadata) int {
	// citation_publication_date or citation_date when present.
	for _, key := range []string{"citation_publication_date", "citation_date", "citation_online_date"} {
		if y := parseYear(meta.First(key)); y > 0 {
			return y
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

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
