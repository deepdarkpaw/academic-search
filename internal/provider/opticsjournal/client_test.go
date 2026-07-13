package opticsjournal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	return filepath.Join(root, "testdata", "platform", "opticsjournal", name)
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
	if _, err := New("ftp://www.opticsjournal.net", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://www.opticsjournal.net", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderOpticsJournal {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestParseDetailFixtureMapping(t *testing.T) {
	t.Parallel()
	data := readFixture(t, "detail.html")
	pageURL := "https://www.opticsjournal.net/Articles/fixture-aid-0001/FullText"
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	work, err := ParseDetail(data, pageURL, retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if work.DOI != "10.3788/cjl.fixture.000001" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.3788/cjl.fixture.000001" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "高功率光纤激光器研究进展" {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author G" || work.Authors[1].Name != "Fixture Author H" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if !strings.Contains(work.Abstract, "高功率光纤激光器") {
		t.Fatalf("abstract = %q", work.Abstract)
	}
	if work.Year != 2024 {
		t.Fatalf("year = %d", work.Year)
	}
	wantAID := "fixture-aid-0001"
	if work.ExternalIDs[domain.ProviderOpticsJournal] != wantAID {
		t.Fatalf("external AID = %#v", work.ExternalIDs)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("records = %d", len(work.ProviderRecords))
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderOpticsJournal {
		t.Fatalf("provider = %q", rec.Provider)
	}
	if rec.OriginalID != wantAID {
		t.Fatalf("original id = %q", rec.OriginalID)
	}
	if rec.SourceURL != pageURL {
		t.Fatalf("source url = %q", rec.SourceURL)
	}
	// world_readable + pdf => free_to_read only (no open license in fixture).
	if rec.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("rights = %q want free_to_read", rec.Rights.Access)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must not invent open_license from world_readable/pdf alone")
	}
	if work.Provenance["title"] == nil || work.Provenance["doi"] == nil || work.Provenance["authors"] == nil {
		t.Fatalf("provenance missing: %#v", work.Provenance)
	}
	if work.Provenance["abstract"] == nil || work.Provenance["year"] == nil {
		t.Fatalf("abstract/year provenance missing")
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	if cand.Provider != domain.ProviderOpticsJournal {
		t.Fatalf("cand provider = %q", cand.Provider)
	}
	if cand.URL != "https://www.opticsjournal.net/Articles/GetArticlePDF/fixture-aid-0001" {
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
	if cand.Confidence != 0.6 {
		t.Fatalf("confidence = %v", cand.Confidence)
	}
	if cand.MIMEType != "application/pdf" {
		t.Fatalf("mime = %q", cand.MIMEType)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("cand rights = %q", cand.Rights.Access)
	}
}

func TestParseDetailOpenLicense(t *testing.T) {
	t.Parallel()
	html := []byte(`<!DOCTYPE html><html><head>
<meta name="citation_doi" content="10.3788/CJL.fixture.000002">
<meta name="citation_title" content="OA Title">
<meta name="citation_author" content="Author A">
<meta name="citation_pdf_url" content="https://www.opticsjournal.net/Articles/GetArticlePDF/aid-oa">
<meta name="dc.rights" content="https://creativecommons.org/licenses/by/4.0/">
</head><body></body></html>`)
	work, err := ParseDetail(html, "https://www.opticsjournal.net/Articles/aid-oa/FullText", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("access = %q", work.ProviderRecords[0].Rights.Access)
	}
	if work.ExternalIDs[domain.ProviderOpticsJournal] != "aid-oa" {
		t.Fatalf("aid = %#v", work.ExternalIDs)
	}
}

func TestGetByPathRelativeAndSameHost(t *testing.T) {
	t.Parallel()
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(readFixture(t, "detail.html"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByPath(context.Background(), "/Articles/fixture-aid-0001/FullText")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/Articles/fixture-aid-0001/FullText" {
		t.Fatalf("path = %q", gotPath)
	}
	if work.DOI != "10.3788/cjl.fixture.000001" {
		t.Fatalf("DOI = %q", work.DOI)
	}

	// Same-host absolute URL allowed.
	work, err = client.GetByPath(context.Background(), server.URL+"/Articles/fixture-aid-0001/FullText")
	if err != nil {
		t.Fatal(err)
	}
	if work.Title == "" {
		t.Fatal("expected title from absolute same-host fetch")
	}
}

func TestGetByPathCrossHostRejected(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.opticsjournal.net", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByPath(context.Background(), "https://evil.example/Articles/x")
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("cross-host code = %s err=%v", apperr.CodeOf(err), err)
	}
	_, err = client.GetByPath(context.Background(), "ftp://www.opticsjournal.net/Articles/x")
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("scheme code = %s err=%v", apperr.CodeOf(err), err)
	}
	_, err = client.GetByPath(context.Background(), "//evil.example/x")
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("scheme-relative code = %s err=%v", apperr.CodeOf(err), err)
	}
	_, err = client.GetByPath(context.Background(), "  ")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty path code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByPathWAFFixture(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(readFixture(t, "waf.html"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByPath(context.Background(), "/Articles/x")
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("WAF code = %s err=%v", apperr.CodeOf(err), err)
	}

	_, err = ParseDetail(readFixture(t, "waf.html"), "https://www.opticsjournal.net/x", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("ParseDetail WAF code = %s", apperr.CodeOf(err))
	}
}

func TestClassifyPDFResponse(t *testing.T) {
	t.Parallel()

	if err := ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("%PDF-1.4")); err != nil {
		t.Fatalf("valid pdf: %v", err)
	}
	if err := ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("\n\r %PDF-1.7")); err != nil {
		t.Fatalf("pdf with leading whitespace: %v", err)
	}

	err := ClassifyPDFResponse(http.StatusOK, "text/html", readFixture(t, "waf.html"))
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("challenge code = %s err=%v", apperr.CodeOf(err), err)
	}

	err = ClassifyPDFResponse(http.StatusOK, "text/html", []byte("<!DOCTYPE html><html><body>login</body></html>"))
	if apperr.CodeOf(err) != apperr.CodeNotPDF {
		t.Fatalf("html not_pdf code = %s err=%v", apperr.CodeOf(err), err)
	}

	err = ClassifyPDFResponse(http.StatusOK, "application/octet-stream", []byte("not a pdf"))
	if apperr.CodeOf(err) != apperr.CodeNotPDF {
		t.Fatalf("missing magic code = %s err=%v", apperr.CodeOf(err), err)
	}

	err = ClassifyPDFResponse(http.StatusNotFound, "application/pdf", []byte("%PDF-1.4"))
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("404 code = %s err=%v", apperr.CodeOf(err), err)
	}
	err = ClassifyPDFResponse(http.StatusTooManyRequests, "text/plain", nil)
	if apperr.CodeOf(err) != apperr.CodeRateLimited {
		t.Fatalf("429 code = %s err=%v", apperr.CodeOf(err), err)
	}
	err = ClassifyPDFResponse(http.StatusForbidden, "text/plain", nil)
	if apperr.CodeOf(err) != apperr.CodeAuthRequired {
		t.Fatalf("403 code = %s err=%v", apperr.CodeOf(err), err)
	}
	err = ClassifyPDFResponse(http.StatusBadGateway, "text/plain", nil)
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("502 code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByPathStatusMapping(t *testing.T) {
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
			_, err = client.GetByPath(context.Background(), "/Articles/x")
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code = %s want %s err=%v", apperr.CodeOf(err), tc.code, err)
			}
		})
	}
}

func TestGetByPathOversized(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, int(maxResponseBytes)+1)
		for i := range chunk {
			chunk[i] = 'b'
		}
		_, _ = w.Write(chunk)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByPath(context.Background(), "/Articles/x")
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("oversized code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByPathContextCancellation(t *testing.T) {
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
	_, err = client.GetByPath(ctx, "/Articles/x")
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestParseDetailMalformedHTMLTolerant(t *testing.T) {
	t.Parallel()
	// Broken markup still parses via goquery; should not panic.
	html := []byte(`<html><head><meta name="citation_title" content="Partial"><meta name="citation_doi" content="10.3788/CJL.fixture.partial"><body><p>unclosed`)
	work, err := ParseDetail(html, "https://www.opticsjournal.net/Articles/partial-aid/FullText", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if work.Title != "Partial" {
		t.Fatalf("title = %q", work.Title)
	}
	if work.DOI != "10.3788/cjl.fixture.partial" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ExternalIDs[domain.ProviderOpticsJournal] != "partial-aid" {
		t.Fatalf("aid = %#v", work.ExternalIDs)
	}
}

func TestExtractAIDFromPDFAndArticles(t *testing.T) {
	t.Parallel()
	if got := extractAID("https://www.opticsjournal.net/Articles/GetArticlePDF/fixture-aid-0001"); got != "fixture-aid-0001" {
		t.Fatalf("pdf aid = %q", got)
	}
	if got := extractAID("https://www.opticsjournal.net/Articles/fixture-aid-0001/FullText"); got != "fixture-aid-0001" {
		t.Fatalf("articles aid = %q", got)
	}
}

func TestAllFixturesLoad(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"detail.html", "waf.html"} {
		if len(readFixture(t, name)) == 0 {
			t.Fatalf("empty fixture %s", name)
		}
	}
}
