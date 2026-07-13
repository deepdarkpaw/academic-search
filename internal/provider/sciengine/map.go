package sciengine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/htmlx"
)

// Wire types for SciEngine search JSON.
type searchResponse struct {
	Form searchForm     `json:"form"`
	List []searchRecord `json:"list"`
}

type searchForm struct {
	Count int `json:"count"`
}

type searchRecord struct {
	RecordID       string       `json:"recordId"`
	RecordBaseID   string       `json:"recordBaseId"`
	DOI            string       `json:"doi"`
	TitleCN        string       `json:"title_cn"`
	TitleEN        string       `json:"title_en"`
	FullnameCN     string       `json:"fullname_cn"`
	FullnameEN     string       `json:"fullname_en"`
	JournalTitleCN string       `json:"journalTitle_cn"`
	JournalTitleEN string       `json:"journalTitle_en"`
	IntroCN        string       `json:"intro_cn"`
	IntroEN        string       `json:"intro_en"`
	PubYear        string       `json:"pubYear"`
	VolumeCode     string       `json:"volumeCode"`
	IssueCode      string       `json:"issueCode"`
	ISSN           string       `json:"issn"`
	FLA            string       `json:"fla"`
	ArticleRight   articleRight `json:"articleRight"`
	BuyStatus      int          `json:"buyStatus"`
	DownloadNum    int64        `json:"downloadNum"`
	TimesCited     int64        `json:"timesCited"`
}

type articleRight struct {
	Access              boolish `json:"access"`
	DisplayResourceName string  `json:"displayResorceName"` // intentional upstream spelling
}

// Wire types for initArticle JSON.
type initResponse struct {
	Article      initArticle  `json:"article"`
	ArticleRight articleRight `json:"articleRight"`
	AuthorList   []initAuthor `json:"authorList"`
	PDFPath      string       `json:"pdfPath"` // top-level parse service URL; never used as candidate
	MetaInfo     initMetaInfo `json:"metaInfo"`
}

type initArticle struct {
	ID           string `json:"id"`
	BaseID       string `json:"baseId"`
	DOI          string `json:"doi"`
	Title        string `json:"title"`
	JournalTitle string `json:"journalTitle"`
	ISSN         string `json:"issn"`
	PubYear      string `json:"pubYear"`
	Intro        string `json:"intro"`
	PDFPath      string `json:"pdfPath"`     // relative path; never concatenated into candidate URL
	PDFMarkPath  string `json:"pdfMarkPath"` // relative path; never concatenated into candidate URL
}

type initAuthor struct {
	Name  string `json:"name"`
	Order int    `json:"order"`
}

type initMetaInfo struct {
	DOI  string `json:"doi"`
	ISSN string `json:"issn"`
	FLA  string `json:"fla"`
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

// ParseSearch maps a raw SciEngine search JSON body into a provider SearchPage.
// NextCursor is left empty here; Client.Search sets it from request page and form.count.
// Exported so fixture-based contracts can exercise mapping without HTTP.
func ParseSearch(data []byte, baseURL string, retrievedAt time.Time) (provider.SearchPage, error) {
	page, _, err := parseSearch(data, baseURL, retrievedAt)
	return page, err
}

func parseSearch(data []byte, baseURL string, retrievedAt time.Time) (provider.SearchPage, int, error) {
	if looksLikeHTML(data) {
		if htmlx.IsChallengePage(data) {
			return provider.SearchPage{}, 0, apperr.New(apperr.CodeBrowserVerificationRequired, "sciengine browser verification required")
		}
		return provider.SearchPage{}, 0, apperr.New(apperr.CodeProviderUnavailable, "sciengine returned HTML instead of search JSON")
	}

	var payload searchResponse
	if err := decodeStrictJSON(data, &payload); err != nil {
		return provider.SearchPage{}, 0, apperr.Wrap(apperr.CodeProviderUnavailable, "sciengine search decode", err)
	}

	works := make([]domain.Work, 0, len(payload.List))
	for _, item := range payload.List {
		works = append(works, mapSearchWork(item, baseURL, retrievedAt))
	}
	return provider.SearchPage{Works: works}, payload.Form.Count, nil
}

// ParseArticle maps a raw initArticle JSON body into a domain.Work.
func ParseArticle(data []byte, baseURL string, retrievedAt time.Time) (domain.Work, error) {
	if looksLikeHTML(data) {
		if htmlx.IsChallengePage(data) {
			return domain.Work{}, apperr.New(apperr.CodeBrowserVerificationRequired, "sciengine browser verification required")
		}
		return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "sciengine returned HTML instead of article JSON")
	}

	var payload initResponse
	if err := decodeStrictJSON(data, &payload); err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "sciengine article decode", err)
	}
	return mapArticleWork(payload, baseURL, retrievedAt), nil
}

// ClassifyPDFResponse inspects a /doi/pdf response and reports whether the body
// is a usable PDF. Candidate discovery does not prove PDF availability.
//
// Rules:
//   - HTTP 418 or challenge HTML => CodeBrowserVerificationRequired
//   - non-2xx => rate_limited / auth_required / provider_unavailable as applicable
//   - HTML non-challenge => CodeNotPDF
//   - missing %PDF- magic => CodeNotPDF
//   - valid PDF magic => nil
func ClassifyPDFResponse(status int, contentType string, prefix []byte) error {
	if status == 418 || htmlx.IsChallengePage(prefix) {
		return apperr.New(apperr.CodeBrowserVerificationRequired, "sciengine pdf browser verification required")
	}
	if status < 200 || status >= 300 {
		switch status {
		case http.StatusTooManyRequests:
			return apperr.New(apperr.CodeRateLimited, fmt.Sprintf("sciengine pdf upstream returned status %d", status))
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.New(apperr.CodeAuthRequired, fmt.Sprintf("sciengine pdf upstream returned status %d", status))
		case http.StatusNotFound:
			return apperr.New(apperr.CodeNotFound, fmt.Sprintf("sciengine pdf upstream returned status %d", status))
		default:
			return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("sciengine pdf upstream returned status %d", status))
		}
	}

	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/html") || looksLikeHTML(prefix) {
		if htmlx.IsChallengePage(prefix) {
			return apperr.New(apperr.CodeBrowserVerificationRequired, "sciengine pdf browser verification required")
		}
		return apperr.New(apperr.CodeNotPDF, "sciengine pdf response is HTML")
	}
	if !hasPDFMagic(prefix) {
		return apperr.New(apperr.CodeNotPDF, "sciengine response is not a PDF")
	}
	return nil
}

func mapSearchWork(rec searchRecord, baseURL string, retrievedAt time.Time) domain.Work {
	title := preferLocale(rec.TitleCN, rec.TitleEN)
	abstract := preferLocale(rec.IntroCN, rec.IntroEN)
	authors := mapAuthors(preferLocale(rec.FullnameCN, rec.FullnameEN))
	year := parseYear(rec.PubYear)
	doi, doiOK := domain.NormalizeDOI(rec.DOI)
	baseID := strings.TrimSpace(rec.RecordBaseID)
	recordID := strings.TrimSpace(rec.RecordID)

	landing := ""
	if doiOK {
		landing = absolutize(baseURL, "/IRLA/doi/"+url.PathEscape(doi))
	}

	// Free content is free_to_read only; never invent open_license.
	rights := mapFreeRights(bool(rec.ArticleRight.Access), rec.ArticleRight.DisplayResourceName, retrievedAt)

	originalID := recordID
	if originalID == "" {
		originalID = baseID
	}
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderSciEngine,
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
		CitationCount:   rec.TimesCited,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}

	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if baseID != "" {
		work.ID = "sciengine:" + baseID
	}

	// Stable base identity for ExternalIDs.
	if baseID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderSciEngine: baseID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderSciEngine,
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

	if bool(rec.ArticleRight.Access) && recordID != "" {
		if cand, ok := mapPDFCandidate(baseURL, recordID, landing, rights, retrievedAt); ok {
			work.FullTextCandidates = []domain.FullTextCandidate{cand}
		}
	}
	return work
}

func mapArticleWork(payload initResponse, baseURL string, retrievedAt time.Time) domain.Work {
	art := payload.Article
	title := collapseWS(art.Title)
	abstract := collapseWS(art.Intro)
	authors := mapOrderedAuthors(payload.AuthorList)
	year := parseYear(art.PubYear)
	doi, doiOK := domain.NormalizeDOI(art.DOI)
	if !doiOK {
		doi, doiOK = domain.NormalizeDOI(payload.MetaInfo.DOI)
	}
	baseID := strings.TrimSpace(art.BaseID)
	articleID := strings.TrimSpace(art.ID)

	landing := ""
	if doiOK {
		landing = absolutize(baseURL, "/IRLA/doi/"+url.PathEscape(doi))
	}

	rights := mapFreeRights(bool(payload.ArticleRight.Access), payload.ArticleRight.DisplayResourceName, retrievedAt)

	// Keep ID distinction: ExternalID=baseId; ProviderRecord OriginalID=article.id.
	originalID := articleID
	if originalID == "" {
		originalID = baseID
	}
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderSciEngine,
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
	} else if baseID != "" {
		work.ID = "sciengine:" + baseID
	}

	if baseID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderSciEngine: baseID,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderSciEngine,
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

	// PDF endpoint uses article.id only; never concatenate pdfPath fields.
	if bool(payload.ArticleRight.Access) && articleID != "" {
		if cand, ok := mapPDFCandidate(baseURL, articleID, landing, rights, retrievedAt); ok {
			work.FullTextCandidates = []domain.FullTextCandidate{cand}
		}
	}
	return work
}

func mapFreeRights(access bool, displayName string, retrievedAt time.Time) domain.RightsStatus {
	if !access {
		return domain.RightsStatus{Access: domain.AccessUnknown}
	}
	evidence := "sciengine articleRight.access=true"
	if name := strings.TrimSpace(displayName); name != "" {
		evidence += " displayResorceName=" + name
	}
	return domain.RightsStatus{
		Access:     domain.AccessFreeToRead,
		Evidence:   evidence,
		VerifiedAt: retrievedAt,
	}
}

func mapPDFCandidate(baseURL, articleID, landing string, rights domain.RightsStatus, retrievedAt time.Time) (domain.FullTextCandidate, bool) {
	id := strings.TrimSpace(articleID)
	if id == "" {
		return domain.FullTextCandidate{}, false
	}
	// Candidate path uses the display/version id only.
	pdfURL := absolutize(baseURL, "/doi/pdf/"+url.PathEscape(id))
	if pdfURL == "" {
		return domain.FullTextCandidate{}, false
	}
	candRights := rights
	if candRights.Evidence == "" {
		candRights.Evidence = "sciengine pdf candidate"
	}
	candRights.Evidence += "; verification may be required before download"
	if candRights.VerifiedAt.IsZero() {
		candRights.VerifiedAt = retrievedAt
	}
	return domain.FullTextCandidate{
		Provider:       domain.ProviderSciEngine,
		URL:            pdfURL,
		LandingPageURL: landing,
		Version:        domain.VersionPublished,
		Rights:         candRights,
		Auth:           domain.AuthNone,
		Confidence:     0.6,
		MIMEType:       "application/pdf",
	}, true
}

func mapAuthors(raw string) []domain.Author {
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

func mapOrderedAuthors(list []initAuthor) []domain.Author {
	if len(list) == 0 {
		return nil
	}
	// Sort by positive order; authors with non-positive order keep relative position after.
	type ranked struct {
		order int
		idx   int
		name  string
	}
	items := make([]ranked, 0, len(list))
	for i, a := range list {
		name := collapseWS(a.Name)
		if name == "" {
			continue
		}
		items = append(items, ranked{order: a.Order, idx: i, name: name})
	}
	sort.SliceStable(items, func(i, j int) bool {
		oi, oj := items[i].order, items[j].order
		// Positive orders sort first ascending; non-positive keep input order after.
		if oi > 0 && oj > 0 {
			if oi != oj {
				return oi < oj
			}
			return items[i].idx < items[j].idx
		}
		if oi > 0 {
			return true
		}
		if oj > 0 {
			return false
		}
		return items[i].idx < items[j].idx
	})
	out := make([]domain.Author, 0, len(items))
	for _, item := range items {
		out = append(out, domain.Author{Name: item.name})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func preferLocale(cn, en string) string {
	cn = collapseWS(cn)
	if cn != "" {
		return cn
	}
	return collapseWS(en)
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

func hasPDFMagic(prefix []byte) bool {
	trim := bytes.TrimLeft(prefix, "\r\n\t\x00 ")
	return bytes.HasPrefix(trim, []byte("%PDF-"))
}

func addProvenance(m map[string][]domain.FieldSource, field, value string, source domain.FieldSource) {
	if strings.TrimSpace(value) == "" {
		return
	}
	m[field] = []domain.FieldSource{source}
}
