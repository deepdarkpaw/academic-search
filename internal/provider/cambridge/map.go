package cambridge

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/htmlx"

	"github.com/PuerkitoBio/goquery"
)

var productIDPattern = regexp.MustCompile(`(?i)\b([0-9A-F]{32})\b`)

// ParseSearch maps a raw Cambridge Core / HPLSE listing HTML body into SearchPage.
// baseURL absolutizes article URLs. Pagination cursor is left empty here; the
// client sets NextCursor from entry count versus requested limit.
func ParseSearch(data []byte, baseURL string, retrievedAt time.Time) (provider.SearchPage, error) {
	if htmlx.IsChallengePage(data) {
		return provider.SearchPage{}, apperr.New(apperr.CodeCaptcha, "cambridge captcha challenge")
	}

	doc, err := htmlx.ParseDocument(data)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "cambridge search parse", err)
	}

	works := make([]domain.Work, 0)
	doc.Find("article.result-item, article[data-doi], .result-item[data-doi], article").Each(func(_ int, sel *goquery.Selection) {
		work, ok := mapSearchArticle(sel, baseURL, retrievedAt)
		if !ok {
			return
		}
		works = append(works, work)
	})

	return provider.SearchPage{Works: works}, nil
}

// ParseDetail maps a raw Cambridge Core article HTML page into a domain.Work.
// pageURL is the landing page used for provenance and candidate landing.
func ParseDetail(data []byte, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	if htmlx.IsChallengePage(data) {
		return domain.Work{}, apperr.New(apperr.CodeCaptcha, "cambridge captcha challenge")
	}

	meta, err := htmlx.ParseMetadata(data)
	if err != nil {
		return domain.Work{}, apperr.Wrap(apperr.CodeProviderUnavailable, "cambridge detail parse", err)
	}
	return mapDetailWork(meta, pageURL, retrievedAt)
}

func mapSearchArticle(sel *goquery.Selection, baseURL string, retrievedAt time.Time) (domain.Work, bool) {
	rawDOI, _ := sel.Attr("data-doi")
	if strings.TrimSpace(rawDOI) == "" {
		rawDOI = firstText(sel.Find(".doi a, a[href*='doi.org'], .doi").First())
		rawDOI = strings.TrimPrefix(strings.TrimSpace(rawDOI), "DOI:")
		rawDOI = strings.TrimSpace(rawDOI)
	}
	doi, doiOK := domain.NormalizeDOI(rawDOI)

	titleLink := sel.Find("h3.title a, .title a, a.title").First()
	title := collapseWS(titleLink.Text())
	if title == "" {
		title = collapseWS(sel.Find("h3, .title").First().Text())
	}

	href, _ := titleLink.Attr("href")
	if strings.TrimSpace(href) == "" {
		href, _ = sel.Find("a.article-url, a[href*='/article/']").First().Attr("href")
	}
	sourceURL := absolutize(baseURL, href)

	authors := mapSearchAuthors(sel)
	year := parseYear(firstAttr(sel.Find("[data-date], .published-date, time").First(), "data-date", "datetime"))
	if year == 0 {
		year = parseYear(firstText(sel.Find(".published-date, time, .date").First()))
	}

	productID := extractProductID(sourceURL)
	originalID := productID
	if originalID == "" && doiOK {
		originalID = doi
	}
	if originalID == "" && title == "" && sourceURL == "" {
		return domain.Work{}, false
	}

	// Search listing has no reliable license signal.
	rights := domain.RightsStatus{Access: domain.AccessUnknown}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderCambridge,
		OriginalID:  originalID,
		SourceURL:   sourceURL,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		Authors:         authors,
		Year:            year,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}
	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if originalID != "" {
		work.ID = "cambridge:" + originalID
	}

	if productID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCambridge: productID,
		}
	} else if doiOK {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCambridge: doi,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderCambridge,
		RecordID:    record.OriginalID,
		SourceURL:   record.SourceURL,
		RetrievedAt: retrievedAt,
	}
	addProvenance(work.Provenance, "doi", work.DOI, source)
	addProvenance(work.Provenance, "title", work.Title, source)
	if len(work.Authors) > 0 {
		work.Provenance["authors"] = []domain.FieldSource{source}
	}
	if work.Year != 0 {
		work.Provenance["year"] = []domain.FieldSource{source}
	}
	return work, true
}

func mapDetailWork(meta htmlx.Metadata, pageURL string, retrievedAt time.Time) (domain.Work, error) {
	rawDOI := firstNonEmpty(
		meta.First("citation_doi"),
		strings.TrimPrefix(meta.First("dc.identifier"), "doi:"),
		meta.First("dc.identifier"),
	)
	doi, doiOK := domain.NormalizeDOI(rawDOI)

	title := collapseWS(firstNonEmpty(meta.First("citation_title"), meta.First("dc.title")))
	authors := mapMetaAuthors(firstNonEmptySlice(
		meta.All("citation_author"),
		meta.All("dc.creator"),
	))
	year := parseYear(firstNonEmpty(
		meta.First("citation_publication_date"),
		meta.First("citation_online_date"),
		meta.First("dc.date"),
	))
	pdfURL := strings.TrimSpace(meta.First("citation_pdf_url"))
	rightsRaw := strings.TrimSpace(firstNonEmpty(meta.First("dc.rights"), meta.First("citation_license")))
	productID := strings.TrimSpace(firstNonEmpty(meta.First("productid"), meta.First("product")))
	if productID == "" {
		productID = extractProductID(pageURL)
	}
	if productID == "" {
		productID = extractProductID(pdfURL)
	}

	landing := strings.TrimSpace(pageURL)
	rights := mapDetailRights(rightsRaw, pdfURL != "", retrievedAt)

	originalID := productID
	if originalID == "" && doiOK {
		originalID = doi
	}

	record := domain.ProviderRecord{
		Provider:    domain.ProviderCambridge,
		OriginalID:  originalID,
		SourceURL:   landing,
		RetrievedAt: retrievedAt,
		Rights:      rights,
	}

	work := domain.Work{
		Title:           title,
		Authors:         authors,
		Year:            year,
		ProviderRecords: []domain.ProviderRecord{record},
		Provenance:      map[string][]domain.FieldSource{},
	}
	if doiOK {
		work.DOI = doi
		work.ID = "doi:" + doi
	} else if originalID != "" {
		work.ID = "cambridge:" + originalID
	}

	if productID != "" {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCambridge: productID,
		}
	} else if doiOK {
		work.ExternalIDs = map[domain.Provider]string{
			domain.ProviderCambridge: doi,
		}
	}

	source := domain.FieldSource{
		Provider:    domain.ProviderCambridge,
		RecordID:    record.OriginalID,
		SourceURL:   record.SourceURL,
		RetrievedAt: retrievedAt,
	}
	addProvenance(work.Provenance, "doi", work.DOI, source)
	addProvenance(work.Provenance, "title", work.Title, source)
	if len(work.Authors) > 0 {
		work.Provenance["authors"] = []domain.FieldSource{source}
	}
	if work.Year != 0 {
		work.Provenance["year"] = []domain.FieldSource{source}
	}

	if pdfURL != "" {
		resolved := absolutize(landing, pdfURL)
		if resolved == "" && (strings.HasPrefix(pdfURL, "http://") || strings.HasPrefix(pdfURL, "https://")) {
			resolved = pdfURL
		}
		if resolved != "" {
			work.FullTextCandidates = []domain.FullTextCandidate{{
				Provider:       domain.ProviderCambridge,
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

// mapDetailRights applies Cambridge/HPLSE access policy:
// recognized CC/public-domain rights => open_license;
// HPLSE official PDF with no explicit open license remains free_to_read only.
func mapDetailRights(rightsRaw string, hasPDF bool, retrievedAt time.Time) domain.RightsStatus {
	rightsRaw = strings.TrimSpace(rightsRaw)
	if isRecognizedOpenLicense(rightsRaw) {
		return domain.RightsStatus{
			Access:     domain.AccessOpenLicense,
			License:    rightsRaw,
			LicenseURL: licenseURLFrom(rightsRaw),
			Evidence:   "cambridge dc.rights=" + rightsRaw,
			VerifiedAt: retrievedAt,
		}
	}
	if hasPDF {
		rights := domain.RightsStatus{
			Access:     domain.AccessFreeToRead,
			Evidence:   "cambridge official pdf without explicit open license",
			VerifiedAt: retrievedAt,
		}
		if rightsRaw != "" {
			rights.License = rightsRaw
			rights.Evidence = "cambridge dc.rights=" + rightsRaw
		}
		return rights
	}
	if rightsRaw != "" {
		return domain.RightsStatus{
			Access:     domain.AccessUnknown,
			License:    rightsRaw,
			Evidence:   "cambridge dc.rights=" + rightsRaw,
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

func mapSearchAuthors(sel *goquery.Selection) []domain.Author {
	out := make([]domain.Author, 0)
	sel.Find(".authors .author, .author, [class*='author'] span").Each(func(_ int, a *goquery.Selection) {
		name := collapseWS(a.Text())
		if name == "" {
			return
		}
		out = append(out, domain.Author{Name: name})
	})
	if len(out) > 0 {
		return out
	}
	// Fallback: whole authors container, split on common separators.
	raw := collapseWS(sel.Find(".authors, .author-list").First().Text())
	return splitAuthors(raw)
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

func extractProductID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Prefer the terminal 32-hex path segment (Cambridge product id).
	// Do not ResolveURL(raw, ".") — that strips the final path segment.
	path := raw
	if i := strings.Index(path, "://"); i >= 0 {
		if j := strings.Index(path[i+3:], "/"); j >= 0 {
			path = path[i+3+j:]
		}
	}
	if q := strings.IndexAny(path, "?#"); q >= 0 {
		path = path[:q]
	}
	segs := strings.Split(path, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(segs[i])
		if len(seg) == 32 && productIDPattern.MatchString(seg) {
			return strings.ToUpper(seg)
		}
	}
	if m := productIDPattern.FindStringSubmatch(raw); len(m) == 2 {
		return strings.ToUpper(m[1])
	}
	return ""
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

func firstText(sel *goquery.Selection) string {
	if sel == nil || sel.Length() == 0 {
		return ""
	}
	return collapseWS(sel.Text())
}

func firstAttr(sel *goquery.Selection, keys ...string) string {
	if sel == nil || sel.Length() == 0 {
		return ""
	}
	for _, key := range keys {
		if v, ok := sel.Attr(key); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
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
