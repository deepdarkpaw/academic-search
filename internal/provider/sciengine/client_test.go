package sciengine

import (
	"context"
	"io"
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
	return filepath.Join(root, "testdata", "platform", "sciengine", name)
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
	if _, err := New("ftp://www.sciengine.com", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://www.sciengine.com", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderSciEngine {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchFormPathHeadersCursorLimitSpelling(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotHeader http.Header
		gotForm   url.Values
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		gotForm, err = url.ParseQuery(string(body))
		if err != nil {
			t.Errorf("parse form: %v", err)
		}
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		// Raise total count so NextCursor is emitted for page 2 with pageCount 25.
		payload := strings.Replace(
			string(readFixture(t, "search.json")),
			`"count": 1`,
			`"count": 100`,
			1,
		)
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:    "红外激光",
		Limit:    0,
		Cursor:   "2",
		FromYear: 2020,
		ToYear:   2022,
		Authors:  []string{"Fixture Author C", "  ", "Fixture Author D"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	// page 2 * 25 = 50 < 100 => next = 3
	if page.NextCursor != "3" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != "/SciSearch/searchNew" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotHeader.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", gotHeader.Get("User-Agent"))
	}
	if !strings.Contains(gotHeader.Get("Content-Type"), "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q", gotHeader.Get("Content-Type"))
	}
	if gotForm.Get("queryField_a") != "红外激光" {
		t.Fatalf("queryField_a = %q", gotForm.Get("queryField_a"))
	}
	// Intentional misspelling must be preserved.
	if gotForm.Get("jouranlId") != journalBaseID {
		t.Fatalf("jouranlId = %q", gotForm.Get("jouranlId"))
	}
	if gotForm.Get("journalId") != "" {
		t.Fatal("must not send corrected journalId key")
	}
	if gotForm.Get("searchType") != "commonSearch" {
		t.Fatalf("searchType = %q", gotForm.Get("searchType"))
	}
	if gotForm.Get("dept") != "20" {
		t.Fatalf("dept = %q", gotForm.Get("dept"))
	}
	if gotForm.Get("pageCount") != "25" {
		t.Fatalf("pageCount default = %q", gotForm.Get("pageCount"))
	}
	if gotForm.Get("curpage") != "2" {
		t.Fatalf("curpage = %q", gotForm.Get("curpage"))
	}
	if gotForm.Get("pageNumber") != "2" {
		t.Fatalf("pageNumber = %q", gotForm.Get("pageNumber"))
	}
	if gotForm.Get("fullnameStr") != "Fixture Author C; Fixture Author D" {
		t.Fatalf("fullnameStr = %q", gotForm.Get("fullnameStr"))
	}
	if gotForm.Get("searchFromYear") != "2020" || gotForm.Get("searchToYear") != "2022" {
		t.Fatalf("years = %q/%q", gotForm.Get("searchFromYear"), gotForm.Get("searchToYear"))
	}
	// Remaining documented empty fields must be present.
	for _, key := range []string{
		"bookId", "volume", "issue", "journalTitleFilter", "bookTitleStr",
		"fullnameFilter", "themeSearch", "pubYearFilter", "articleTypeFilter",
		"pubYearOrder", "searchScope", "themeFilterStr", "resourseCode",
		"resourceType", "articleTypeStr", "startDate", "endDate", "keywordStr",
	} {
		if _, ok := gotForm[key]; !ok {
			t.Fatalf("missing documented form key %q", key)
		}
	}
}

func TestSearchCursorClampAndInvalid(t *testing.T) {
	t.Parallel()

	client, err := New("https://www.sciengine.com", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{"0", "-1", "1.5", "abc", "1e2", " 2", "2 ", "+3"} {
		_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("cursor %q code = %s err=%v", cur, apperr.CodeOf(err), err)
		}
	}

	var pageCount string
	var curpage string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		pageCount = form.Get("pageCount")
		curpage = form.Get("curpage")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"form":{"count":0},"list":[]}`))
	}))
	defer server.Close()

	client, err = New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Limit: 250, Cursor: ""}); err != nil {
		t.Fatal(err)
	}
	if pageCount != "100" {
		t.Fatalf("clamped pageCount = %q", pageCount)
	}
	if curpage != "1" {
		t.Fatalf("default curpage = %q", curpage)
	}
}

func TestParseSearchFixtureWorkCandidateRightsIDs(t *testing.T) {
	t.Parallel()

	data := readFixture(t, "search.json")
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	page, err := ParseSearch(data, "https://www.sciengine.com", retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	work := page.Works[0]
	if work.DOI != "10.3788/irla20220105" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.3788/irla20220105" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "红外激光探测技术研究" {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author C" || work.Authors[1].Name != "Fixture Author D" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Abstract == "" {
		t.Fatal("abstract empty")
	}
	if work.Year != 2022 {
		t.Fatalf("year = %d", work.Year)
	}
	if work.CitationCount != 5 {
		t.Fatalf("citations = %d", work.CitationCount)
	}
	// ExternalID is stable base identity.
	if work.ExternalIDs[domain.ProviderSciEngine] != "87C8F09AD88C48E1AC7C03969ACEAF24" {
		t.Fatalf("external id = %#v", work.ExternalIDs)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("provider records = %d", len(work.ProviderRecords))
	}
	rec := work.ProviderRecords[0]
	// OriginalID is display/version recordId.
	if rec.Provider != domain.ProviderSciEngine || rec.OriginalID != "BFDE35F283DB45138092CB6ACBBAC5BC" {
		t.Fatalf("record = %#v", rec)
	}
	if !strings.Contains(rec.SourceURL, "/IRLA/doi/") {
		t.Fatalf("landing = %q", rec.SourceURL)
	}
	if rec.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("search rights access = %q", rec.Rights.Access)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("search must not invent open_license from free access")
	}
	if work.Provenance["title"] == nil || work.Provenance["doi"] == nil {
		t.Fatalf("provenance missing: %#v", work.Provenance)
	}

	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	wantURL := "https://www.sciengine.com/doi/pdf/BFDE35F283DB45138092CB6ACBBAC5BC"
	if cand.URL != wantURL {
		t.Fatalf("candidate URL = %q want %q", cand.URL, wantURL)
	}
	if strings.Contains(cand.URL, "87C8F09AD88C48E1AC7C03969ACEAF24") {
		t.Fatal("PDF endpoint must use recordId, not recordBaseId")
	}
	if cand.LandingPageURL != rec.SourceURL {
		t.Fatalf("candidate landing = %q", cand.LandingPageURL)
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
		t.Fatalf("candidate rights = %q", cand.Rights.Access)
	}
	if !strings.Contains(cand.Rights.Evidence, "verification may be required") {
		t.Fatalf("evidence missing verification warning: %q", cand.Rights.Evidence)
	}
	if cand.Provider != domain.ProviderSciEngine {
		t.Fatalf("candidate provider = %q", cand.Provider)
	}
}

func TestSearchPaginationBoundary(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// total == pageCount => no next
		_, _ = w.Write([]byte(`{"form":{"count":25},"list":[]}`))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Limit: 25, Cursor: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" {
		t.Fatalf("NextCursor at boundary = %q", page.NextCursor)
	}

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"form":{"count":26},"list":[]}`))
	}))
	defer server2.Close()
	client2, err := New(server2.URL, server2.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err = client2.Search(context.Background(), provider.SearchRequest{Limit: 25, Cursor: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "2" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}
}

func TestSearchOAOnlyPostFilter(t *testing.T) {
	t.Parallel()
	// access=false record should be dropped when OA-only.
	payload := []byte(`{"form":{"count":1},"list":[{
		"recordId":"R1","recordBaseId":"B1","doi":"10.3788/IRLA20220105",
		"title_cn":"T","title_en":"","fullname_cn":"A","fullname_en":"",
		"journalTitle_cn":"J","journalTitle_en":"","intro_cn":"","intro_en":"",
		"pubYear":"2022","volumeCode":"1","issueCode":"1","issn":"1007-2276","fla":"IRLA",
		"articleRight":{"access":false,"displayResorceName":""},
		"buyStatus":0,"downloadNum":0,"timesCited":0
	}]}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:          "x",
		OpenAccessOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 0 {
		t.Fatalf("OA post-filter should drop closed works, got %d", len(page.Works))
	}
}

func TestGetByDOIExactMatchAndInitPath(t *testing.T) {
	t.Parallel()

	var (
		searchHits int
		initPath   string
		initQuery  url.Values
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/SciSearch/searchNew":
			searchHits++
			_, _ = w.Write(readFixture(t, "search.json"))
		case r.Method == http.MethodGet && r.URL.Path == "/restData/initArticle":
			initPath = r.URL.Path
			initQuery = r.URL.Query()
			_, _ = w.Write(readFixture(t, "init_article.json"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByDOI(context.Background(), "https://doi.org/10.3788/IRLA20220105")
	if err != nil {
		t.Fatal(err)
	}
	if searchHits != 1 {
		t.Fatalf("search hits = %d", searchHits)
	}
	if initPath != "/restData/initArticle" {
		t.Fatalf("init path = %q", initPath)
	}
	if initQuery.Get("articleBaseId") != "87C8F09AD88C48E1AC7C03969ACEAF24" {
		t.Fatalf("articleBaseId = %q", initQuery.Get("articleBaseId"))
	}
	if initQuery.Get("doi") != "10.3788/irla20220105" {
		t.Fatalf("doi query = %q", initQuery.Get("doi"))
	}
	if work.DOI != "10.3788/irla20220105" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ExternalIDs[domain.ProviderSciEngine] != "87C8F09AD88C48E1AC7C03969ACEAF24" {
		t.Fatalf("external = %#v", work.ExternalIDs)
	}
	if work.ProviderRecords[0].OriginalID != "BFDE35F283DB45138092CB6ACBBAC5BC" {
		t.Fatalf("original id = %q", work.ProviderRecords[0].OriginalID)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	if work.FullTextCandidates[0].URL != server.URL+"/doi/pdf/BFDE35F283DB45138092CB6ACBBAC5BC" &&
		work.FullTextCandidates[0].URL != "https://www.sciengine.com/doi/pdf/BFDE35F283DB45138092CB6ACBBAC5BC" {
		// Resolved against test server base.
		if !strings.HasSuffix(work.FullTextCandidates[0].URL, "/doi/pdf/BFDE35F283DB45138092CB6ACBBAC5BC") {
			t.Fatalf("pdf url = %q", work.FullTextCandidates[0].URL)
		}
	}
	if strings.Contains(work.FullTextCandidates[0].URL, "parse/download") {
		t.Fatal("must not use top-level parse service pdfPath")
	}
	if strings.Contains(work.FullTextCandidates[0].URL, "1007-2276") {
		t.Fatal("must not concatenate article.pdfPath")
	}
}

func TestGetByDOINoExactMatchNotFound(t *testing.T) {
	t.Parallel()
	// Different DOI than requested.
	payload := []byte(`{"form":{"count":1},"list":[{
		"recordId":"R1","recordBaseId":"B1","doi":"10.3788/IRLA99999999",
		"title_cn":"T","title_en":"","fullname_cn":"A","fullname_en":"",
		"journalTitle_cn":"J","journalTitle_en":"","intro_cn":"","intro_en":"",
		"pubYear":"2022","articleRight":{"access":true,"displayResorceName":"Free Content"},
		"buyStatus":0,"downloadNum":0,"timesCited":0
	}]}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "10.3788/IRLA20220105")
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByDOIInvalidArgument(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.sciengine.com", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByRecordValidation(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.sciengine.com", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByRecord(context.Background(), "  ", "10.3788/IRLA20220105")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty base code = %s err=%v", apperr.CodeOf(err), err)
	}
	_, err = client.GetByRecord(context.Background(), "base", "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("bad doi code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestParseArticleFixtureIDDistinctionAuthorsRights(t *testing.T) {
	t.Parallel()
	data := readFixture(t, "init_article.json")
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	work, err := ParseArticle(data, "https://www.sciengine.com", retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if work.DOI != "10.3788/irla20220105" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.3788/irla20220105" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "红外激光探测技术研究" {
		t.Fatalf("title = %q", work.Title)
	}
	if work.Year != 2022 {
		t.Fatalf("year = %d", work.Year)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author C" || work.Authors[1].Name != "Fixture Author D" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.ExternalIDs[domain.ProviderSciEngine] != "87C8F09AD88C48E1AC7C03969ACEAF24" {
		t.Fatalf("external baseId = %#v", work.ExternalIDs)
	}
	if work.ProviderRecords[0].OriginalID != "BFDE35F283DB45138092CB6ACBBAC5BC" {
		t.Fatalf("original article.id = %q", work.ProviderRecords[0].OriginalID)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("rights = %q", work.ProviderRecords[0].Rights.Access)
	}
	if work.ProviderRecords[0].Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must not invent open_license")
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	if cand.URL != "https://www.sciengine.com/doi/pdf/BFDE35F283DB45138092CB6ACBBAC5BC" {
		t.Fatalf("pdf url = %q", cand.URL)
	}
	if strings.Contains(cand.URL, "parse/download") || strings.Contains(cand.URL, ".pdf") && strings.Contains(cand.URL, "1007-2276") {
		t.Fatalf("pdf must not use pdfPath fields: %q", cand.URL)
	}
	if cand.Confidence != 0.6 || cand.Auth != domain.AuthNone || cand.Version != domain.VersionPublished {
		t.Fatalf("candidate = %#v", cand)
	}
}

func TestParseArticleAuthorOrderSorting(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"article":{"id":"A1","baseId":"B1","doi":"10.3788/IRLA20220105","title":"T","journalTitle":"J","issn":"1007-2276","pubYear":"2022","intro":""},
		"articleRight":{"access":false,"displayResorceName":""},
		"authorList":[
			{"name":"Third","order":3},
			{"name":"First","order":1},
			{"name":"Second","order":2},
			{"name":"NoOrder","order":0}
		],
		"pdfPath":"https://www.sciengine.com/parse/download/pdf"
	}`)
	work, err := ParseArticle(raw, "https://www.sciengine.com", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(work.Authors) != 4 {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Authors[0].Name != "First" || work.Authors[1].Name != "Second" || work.Authors[2].Name != "Third" {
		t.Fatalf("ordered authors = %#v", work.Authors)
	}
	if work.Authors[3].Name != "NoOrder" {
		t.Fatalf("non-positive order author = %q", work.Authors[3].Name)
	}
	if len(work.FullTextCandidates) != 0 {
		t.Fatal("no PDF candidate when access=false")
	}
}

func TestClassifyPDFResponse(t *testing.T) {
	t.Parallel()
	waf := readFixture(t, "waf.html")

	if err := ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("%PDF-1.7\n")); err != nil {
		t.Fatalf("valid pdf: %v", err)
	}
	if err := ClassifyPDFResponse(http.StatusOK, "application/octet-stream", []byte("\n%PDF-1.4")); err != nil {
		t.Fatalf("valid pdf with whitespace: %v", err)
	}
	if apperr.CodeOf(ClassifyPDFResponse(418, "text/html", waf)) != apperr.CodeBrowserVerificationRequired {
		t.Fatal("418 should be browser_verification_required")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "text/html", waf)) != apperr.CodeBrowserVerificationRequired {
		t.Fatal("challenge HTML should be browser_verification_required")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "text/html", []byte("<html><body>not challenge</body></html>"))) != apperr.CodeNotPDF {
		t.Fatal("non-challenge HTML should be not_pdf")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("not a pdf"))) != apperr.CodeNotPDF {
		t.Fatal("missing magic should be not_pdf")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusTooManyRequests, "application/pdf", []byte("%PDF-1.7"))) != apperr.CodeRateLimited {
		t.Fatal("429 should be rate_limited")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusUnauthorized, "application/pdf", []byte("%PDF-1.7"))) != apperr.CodeAuthRequired {
		t.Fatal("401 should be auth_required")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusForbidden, "application/pdf", []byte("%PDF-1.7"))) != apperr.CodeAuthRequired {
		t.Fatal("403 should be auth_required")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusBadGateway, "application/pdf", []byte("%PDF-1.7"))) != apperr.CodeProviderUnavailable {
		t.Fatal("502 should be provider_unavailable")
	}
}

func TestChallengeBrowserVerification(t *testing.T) {
	t.Parallel()
	challenge := readFixture(t, "waf.html")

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
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("search waf code = %s err=%v", apperr.CodeOf(err), err)
	}

	_, err = ParseSearch(challenge, "https://www.sciengine.com", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("ParseSearch waf code = %s", apperr.CodeOf(err))
	}
	_, err = ParseArticle(challenge, "https://www.sciengine.com", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("ParseArticle waf code = %s", apperr.CodeOf(err))
	}
}

func TestStatus418BrowserVerification(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(418)
		_, _ = w.Write(readFixture(t, "waf.html"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeBrowserVerificationRequired {
		t.Fatalf("418 code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestParseSearchMalformedTrailingOversized(t *testing.T) {
	t.Parallel()

	_, err := ParseSearch([]byte(`{"form":`), "https://www.sciengine.com", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("malformed code = %s err=%v", apperr.CodeOf(err), err)
	}

	_, err = ParseSearch([]byte(`{"form":{"count":0},"list":[]}{"x":1}`), "https://www.sciengine.com", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("trailing code = %s err=%v", apperr.CodeOf(err), err)
	}
	if err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("expected trailing error, got %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := bytesRepeat('a', int(maxResponseBytes)+1)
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

func TestAllFixturesLoad(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"search.json", "init_article.json", "waf.html"} {
		if len(readFixture(t, name)) == 0 {
			t.Fatalf("empty fixture %s", name)
		}
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
