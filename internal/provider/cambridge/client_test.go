package cambridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	return filepath.Join(root, "testdata", "platform", "cambridge", name)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(fixturePath(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNewRequiresValidBaseURL(t *testing.T) {
	t.Parallel()
	if _, err := New("://bad", nil, "ua"); err == nil {
		t.Fatal("expected invalid base URL error")
	}
	if _, err := New("ftp://www.cambridge.org", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://www.cambridge.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderCambridge {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchRequestParamsPathHeaders(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotQuery  url.Values
		gotHeader http.Header
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		gotHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(readFixture(t, "search.html"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:   "laser plasma",
		Authors: []string{"Fixture Author I"},
		Limit:   10,
		Cursor:  "2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	// Parsed entries (1) < limit (10) => empty next cursor.
	if page.NextCursor != "" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}

	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != listingPath {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery.Get("q") != "laser plasma Fixture Author I" {
		t.Fatalf("q = %q", gotQuery.Get("q"))
	}
	if gotQuery.Get("searchWithinIds") != searchWithinIDs {
		t.Fatalf("searchWithinIds = %q", gotQuery.Get("searchWithinIds"))
	}
	if gotQuery.Get("pageNum") != "2" {
		t.Fatalf("pageNum = %q", gotQuery.Get("pageNum"))
	}
	// Venue filters must not be sent.
	if gotQuery.Get("issn") != "" || gotQuery.Get("journal") != "" {
		t.Fatalf("unexpected venue params: %v", gotQuery)
	}
	if gotHeader.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", gotHeader.Get("User-Agent"))
	}
	if !strings.Contains(gotHeader.Get("Accept"), "text/html") {
		t.Fatalf("Accept = %q", gotHeader.Get("Accept"))
	}
}

func TestSearchPaginationWhenFullPage(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(readFixture(t, "search.html"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:  "laser",
		Limit:  1,
		Cursor: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "2" {
		t.Fatalf("NextCursor = %q want 2", page.NextCursor)
	}
}

func TestSearchCursorInvalid(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.cambridge.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{"0", "-1", "1.5", "abc", " 2", "2 ", "+3"} {
		_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("cursor %q code = %s err=%v", cur, apperr.CodeOf(err), err)
		}
	}
}

func TestParseSearchFixtureMapping(t *testing.T) {
	t.Parallel()
	data := readFixture(t, "search.html")
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	page, err := ParseSearch(data, "https://www.cambridge.org", retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	work := page.Works[0]
	if work.DOI != "10.1017/hpl.fixture.0001" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1017/hpl.fixture.0001" {
		t.Fatalf("ID = %q", work.ID)
	}
	if !strings.Contains(work.Title, "High-intensity laser") {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author I" || work.Authors[1].Name != "Fixture Author J" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Year != 2023 {
		t.Fatalf("year = %d", work.Year)
	}
	wantProduct := "ABCDEF0123456789ABCDEF0123456789"
	if work.ExternalIDs[domain.ProviderCambridge] != wantProduct {
		t.Fatalf("external product id = %#v", work.ExternalIDs)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("records = %d", len(work.ProviderRecords))
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderCambridge {
		t.Fatalf("provider = %q", rec.Provider)
	}
	if rec.OriginalID != wantProduct {
		t.Fatalf("original id = %q", rec.OriginalID)
	}
	if !strings.HasPrefix(rec.SourceURL, "https://www.cambridge.org/core/journals/") {
		t.Fatalf("source url = %q", rec.SourceURL)
	}
	if !strings.Contains(rec.SourceURL, wantProduct) {
		t.Fatalf("source url missing product: %q", rec.SourceURL)
	}
	if rec.Rights.Access != domain.AccessUnknown {
		t.Fatalf("search rights = %q", rec.Rights.Access)
	}
	if work.Provenance["title"] == nil || work.Provenance["doi"] == nil || work.Provenance["authors"] == nil {
		t.Fatalf("provenance missing: %#v", work.Provenance)
	}
	if work.Provenance["year"] == nil {
		t.Fatalf("year provenance missing")
	}
}

func TestParseDetailFixtureOpenLicenseAndCandidate(t *testing.T) {
	t.Parallel()
	data := readFixture(t, "detail.html")
	pageURL := "https://www.cambridge.org/core/journals/high-power-laser-science-and-engineering/article/fixture-hplse-article/ABCDEF0123456789ABCDEF0123456789"
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	work, err := ParseDetail(data, pageURL, retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if work.DOI != "10.1017/hpl.fixture.0001" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1017/hpl.fixture.0001" {
		t.Fatalf("ID = %q", work.ID)
	}
	if !strings.Contains(work.Title, "High-intensity laser") {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Year != 2023 {
		t.Fatalf("year = %d", work.Year)
	}
	wantProduct := "ABCDEF0123456789ABCDEF0123456789"
	if work.ExternalIDs[domain.ProviderCambridge] != wantProduct {
		t.Fatalf("external = %#v", work.ExternalIDs)
	}
	rec := work.ProviderRecords[0]
	if rec.OriginalID != wantProduct {
		t.Fatalf("original id = %q", rec.OriginalID)
	}
	if rec.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("rights = %q want open_license", rec.Rights.Access)
	}
	if !strings.Contains(rec.Rights.License, "creativecommons.org/licenses/by/4.0") {
		t.Fatalf("license = %q", rec.Rights.License)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	if cand.Provider != domain.ProviderCambridge {
		t.Fatalf("cand provider = %q", cand.Provider)
	}
	if !strings.Contains(cand.URL, "ABCDEF0123456789ABCDEF0123456789") {
		t.Fatalf("pdf url = %q", cand.URL)
	}
	if cand.LandingPageURL != pageURL {
		t.Fatalf("landing = %q", cand.LandingPageURL)
	}
	if cand.Version != domain.VersionPublished {
		t.Fatalf("version = %q", cand.Version)
	}
	if cand.Auth != domain.AuthNone {
		t.Fatalf("auth = %q", cand.Auth)
	}
	if cand.Confidence != 0.95 {
		t.Fatalf("confidence = %v", cand.Confidence)
	}
	if cand.MIMEType != "application/pdf" {
		t.Fatalf("mime = %q", cand.MIMEType)
	}
	if cand.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("cand rights = %q", cand.Rights.Access)
	}
}

func TestParseDetailFreeToReadWithoutOpenLicense(t *testing.T) {
	t.Parallel()
	html := []byte(`<!DOCTYPE html><html><head>
<meta name="citation_doi" content="10.1017/hpl.fixture.0001">
<meta name="citation_title" content="T">
<meta name="citation_pdf_url" content="https://www.cambridge.org/core/services/aop-cambridge-core/content/view/ABCDEF0123456789ABCDEF0123456789/x.pdf/y.pdf">
<meta name="productId" content="ABCDEF0123456789ABCDEF0123456789">
</head><body></body></html>`)
	work, err := ParseDetail(html, "https://www.cambridge.org/core/article/x/ABCDEF0123456789ABCDEF0123456789", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("access = %q", work.ProviderRecords[0].Rights.Access)
	}
	if work.ProviderRecords[0].Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must not invent open_license without rights meta")
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
}

func TestGetByDOIDetailFlow(t *testing.T) {
	t.Parallel()

	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if strings.Contains(r.URL.Path, "/listing") {
			_, _ = w.Write(readFixture(t, "search.html"))
			return
		}
		if strings.Contains(r.URL.Path, "/article/") {
			_, _ = w.Write(readFixture(t, "detail.html"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByDOI(context.Background(), "https://doi.org/10.1017/hpl.fixture.0001")
	if err != nil {
		t.Fatal(err)
	}
	if work.DOI != "10.1017/hpl.fixture.0001" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("rights = %q", work.ProviderRecords[0].Rights.Access)
	}
	if len(paths) < 2 {
		t.Fatalf("expected search then detail, paths=%v", paths)
	}
	if paths[0] != listingPath {
		t.Fatalf("first path = %q", paths[0])
	}
	if !strings.Contains(paths[1], "/article/") {
		t.Fatalf("second path = %q", paths[1])
	}
}

func TestGetByDOINotFound(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Return fixture with a different DOI.
		_, _ = w.Write(readFixture(t, "search.html"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "10.1017/hpl.other.9999")
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByDOIInvalid(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.cambridge.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestDetailRejectsCrossOriginURL(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.cambridge.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.newAbsoluteGetRequest(context.Background(), "https://evil.example/article")
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
	}
}

func TestChallengeCaptcha(t *testing.T) {
	t.Parallel()
	challenge := []byte(`<!DOCTYPE html><html><body>Access Verification captcha</body></html>`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(challenge)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("search captcha code = %s err=%v", apperr.CodeOf(err), err)
	}
	_, err = ParseSearch(challenge, "https://www.cambridge.org", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("ParseSearch captcha = %s", apperr.CodeOf(err))
	}
	_, err = ParseDetail(challenge, "https://www.cambridge.org/x", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("ParseDetail captcha = %s", apperr.CodeOf(err))
	}
}

func TestSearchStatusMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		code   apperr.Code
	}{
		{http.StatusNotFound, apperr.CodeNotFound},
		{http.StatusTooManyRequests, apperr.CodeRateLimited},
		{http.StatusUnauthorized, apperr.CodeAuthRequired},
		{http.StatusForbidden, apperr.CodeAuthRequired},
		{http.StatusBadGateway, apperr.CodeProviderUnavailable},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("upstream error"))
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client(), "ua")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code = %s want %s err=%v", apperr.CodeOf(err), tc.code, err)
			}
		})
	}
}

func TestSearchOversized(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, int(maxResponseBytes)+1)
		for i := range chunk {
			chunk[i] = 'a'
		}
		_, _ = w.Write(chunk)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("oversized code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestSearchContextCancellation(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Search(ctx, provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestSearchYearAndOAPostFilter(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(readFixture(t, "search.html"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:    "laser",
		FromYear: 2020,
		ToYear:   2022,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 0 {
		t.Fatalf("year post-filter should drop 2023 work, got %d", len(page.Works))
	}

	// Search rights are unknown => OA-only drops.
	page, err = client.Search(context.Background(), provider.SearchRequest{
		Query:          "laser",
		OpenAccessOnly: true,
		FromYear:       2023,
		ToYear:         2023,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 0 {
		t.Fatalf("OA post-filter should drop unknown rights, got %d", len(page.Works))
	}
}

func TestAllFixturesLoad(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"search.html", "detail.html"} {
		if len(readFixture(t, name)) == 0 {
			t.Fatalf("empty fixture %s", name)
		}
	}
}

func TestExtractProductIDTerminalHex(t *testing.T) {
	t.Parallel()
	id := extractProductID("https://www.cambridge.org/core/journals/high-power-laser-science-and-engineering/article/fixture-hplse-article/ABCDEF0123456789ABCDEF0123456789")
	if id != "ABCDEF0123456789ABCDEF0123456789" {
		t.Fatalf("product id = %q", id)
	}
}
