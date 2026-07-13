package hplpb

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
	return filepath.Join(root, "testdata", "platform", "hplpb", name)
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
	if _, err := New("ftp://www.hplpb.com.cn", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://www.hplpb.com.cn", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderHPLPB {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchFormPathHeadersCursorLimit(t *testing.T) {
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
		// Content-Type often text/plain for this endpoint.
		w.Header().Set("Content-Type", "text/plain;charset=UTF-8")
		_, _ = w.Write(readFixture(t, "search.json"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:  "脉冲功率",
		Limit:  0,
		Cursor: "2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	if page.NextCursor != "2" {
		// fixture currentpage=1 totalpage=51 => next is 2 regardless of request cursor
		// Wait: response currentpage is from body (1), next = 2. Good.
	}
	if page.NextCursor != "2" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != "/data/search/searchResult" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotHeader.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", gotHeader.Get("User-Agent"))
	}
	if !strings.Contains(gotHeader.Get("Content-Type"), "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q", gotHeader.Get("Content-Type"))
	}
	if gotForm.Get("searchWord") != "脉冲功率" {
		t.Fatalf("searchWord = %q", gotForm.Get("searchWord"))
	}
	if gotForm.Get("searchField") != "" {
		t.Fatalf("searchField = %q", gotForm.Get("searchField"))
	}
	if gotForm.Get("searchType") != "0" {
		t.Fatalf("searchType = %q", gotForm.Get("searchType"))
	}
	if gotForm.Get("orderBy") != "" || gotForm.Get("otherConditions") != "" ||
		gotForm.Get("analyzeWord") != "" || gotForm.Get("actualSearchField") != "" {
		t.Fatalf("empty fields not preserved: %#v", gotForm)
	}
	if gotForm.Get("language") != "cn" {
		t.Fatalf("language = %q", gotForm.Get("language"))
	}
	if gotForm.Get("maxresult") != "25" {
		t.Fatalf("maxresult default = %q", gotForm.Get("maxresult"))
	}
	if gotForm.Get("currentpage") != "2" {
		t.Fatalf("currentpage = %q", gotForm.Get("currentpage"))
	}
	if gotForm.Get("journalId") != journalID {
		t.Fatalf("journalId = %q", gotForm.Get("journalId"))
	}
}

func TestSearchAuthorsOnlyUsesAuthorField(t *testing.T) {
	t.Parallel()

	var gotForm url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(`{"result":"success","data":{"pagerFilter":{"currentpage":1,"maxresult":10,"totalpage":1,"totalrecord":0,"records":[]},"sortField":{}}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{
		Authors: []string{"Fixture Author A", "  ", "Fixture Author B"},
	}); err != nil {
		t.Fatal(err)
	}
	if gotForm.Get("searchWord") != "Fixture Author A; Fixture Author B" {
		t.Fatalf("searchWord = %q", gotForm.Get("searchWord"))
	}
	if gotForm.Get("searchField") != "authorNameCn" {
		t.Fatalf("searchField = %q", gotForm.Get("searchField"))
	}
}

func TestSearchDoesNotForceCombineAuthorsWithQuery(t *testing.T) {
	t.Parallel()

	var gotForm url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(readFixture(t, "search.json"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:   "脉冲功率",
		Authors: []string{"No Match Author"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotForm.Get("searchWord") != "脉冲功率" {
		t.Fatalf("searchWord = %q", gotForm.Get("searchWord"))
	}
	if gotForm.Get("searchField") != "" {
		t.Fatalf("searchField should stay empty with query: %q", gotForm.Get("searchField"))
	}
	// Post-filter removes non-matching authors.
	if len(page.Works) != 0 {
		t.Fatalf("expected author post-filter to drop works, got %d", len(page.Works))
	}
}

func TestSearchCursorClampAndInvalid(t *testing.T) {
	t.Parallel()

	client, err := New("https://www.hplpb.com.cn", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{"0", "-1", "1.5", "abc", "1e2", " 2", "2 ", "+3"} {
		_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("cursor %q code = %s err=%v", cur, apperr.CodeOf(err), err)
		}
	}

	var maxresult string
	var currentpage string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		maxresult = form.Get("maxresult")
		currentpage = form.Get("currentpage")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(`{"result":"success","data":{"pagerFilter":{"currentpage":1,"maxresult":100,"totalpage":1,"totalrecord":0,"records":[]},"sortField":{}}}`))
	}))
	defer server.Close()

	client, err = New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Limit: 250, Cursor: ""}); err != nil {
		t.Fatal(err)
	}
	if maxresult != "100" {
		t.Fatalf("clamped maxresult = %q", maxresult)
	}
	if currentpage != "1" {
		t.Fatalf("default currentpage = %q", currentpage)
	}
}

func TestParseSearchFixtureWorkCandidateRightsPagination(t *testing.T) {
	t.Parallel()

	data := readFixture(t, "search.json")
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	page, err := ParseSearch(data, "https://www.hplpb.com.cn", retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "2" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	work := page.Works[0]
	if work.DOI != "10.11884/hplpb202638.260136" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.11884/hplpb202638.260136" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "脉冲功率技术研究进展" {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author A" || work.Authors[1].Name != "Fixture Author B" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Abstract == "" {
		t.Fatal("abstract empty")
	}
	if work.Year != 2026 {
		t.Fatalf("year = %d", work.Year)
	}
	if work.ExternalIDs[domain.ProviderHPLPB] != "a1b2c3d4-e5f6-7890-abcd-ef1234567890" {
		t.Fatalf("external id = %#v", work.ExternalIDs)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("provider records = %d", len(work.ProviderRecords))
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderHPLPB || rec.OriginalID != "a1b2c3d4-e5f6-7890-abcd-ef1234567890" {
		t.Fatalf("record = %#v", rec)
	}
	if !strings.Contains(rec.SourceURL, "/cn/article/doi/") {
		t.Fatalf("landing = %q", rec.SourceURL)
	}
	if rec.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("search rights access = %q", rec.Rights.Access)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("search must not invent open_license from pdfAccess")
	}
	if work.Provenance["title"] == nil || work.Provenance["doi"] == nil {
		t.Fatalf("provenance missing: %#v", work.Provenance)
	}

	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	wantURL := "https://www.hplpb.com.cn/cn/article/pdf/preview/10.11884%2Fhplpb202638.260136.pdf"
	if cand.URL != wantURL {
		t.Fatalf("candidate URL = %q want %q", cand.URL, wantURL)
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
	if cand.Confidence != 0.85 {
		t.Fatalf("confidence = %v", cand.Confidence)
	}
	if cand.MIMEType != "application/pdf" {
		t.Fatalf("mime = %q", cand.MIMEType)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidate rights = %q", cand.Rights.Access)
	}
	if cand.Provider != domain.ProviderHPLPB {
		t.Fatalf("candidate provider = %q", cand.Provider)
	}
}

func TestParseSearchStripsHighlightMarkup(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"result":"success","data":{"pagerFilter":{"currentpage":1,"maxresult":10,"totalpage":1,"totalrecord":1,"records":[{
		"id":"x",
		"doi":"10.11884/HPLPB202638.260136",
		"titleCn":"脉冲<hl>功率</hl>  技术",
		"titleEn":"",
		"authorNameCn":"Author <hl>A</hl>; Author B",
		"authorNameEn":"",
		"year":"2026",
		"abstractinfoCn":"摘要 <hl>高亮</hl>",
		"abstractinfoEn":"",
		"pdfAccess":false,
		"articleBusiness":{}
	}]},"sortField":{}}}`)
	page, err := ParseSearch(raw, "https://www.hplpb.com.cn", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	work := page.Works[0]
	if work.Title != "脉冲功率 技术" {
		t.Fatalf("title = %q", work.Title)
	}
	if work.Authors[0].Name != "Author A" {
		t.Fatalf("author = %#v", work.Authors)
	}
	if work.Abstract != "摘要 高亮" {
		t.Fatalf("abstract = %q", work.Abstract)
	}
	if strings.Contains(work.Title, "<hl>") || strings.Contains(work.Abstract, "</hl>") {
		t.Fatal("highlight markup not stripped")
	}
}

func TestParseSearchPaginationBoundary(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"result":"success","data":{"pagerFilter":{"currentpage":51,"maxresult":10,"totalpage":51,"totalrecord":503,"records":[]},"sortField":{}}}`)
	page, err := ParseSearch(raw, "https://www.hplpb.com.cn", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" {
		t.Fatalf("NextCursor at last page = %q", page.NextCursor)
	}
}

func TestGetByDOIPathAndParseDetailOpenLicense(t *testing.T) {
	t.Parallel()

	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(readFixture(t, "detail.html"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByDOI(context.Background(), "https://doi.org/10.11884/HPLPB202638.260136")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/cn/article/doi/10.11884%2Fhplpb202638.260136" &&
		gotPath != "/cn/article/doi/10.11884%2FHPLPB202638.260136" {
		// NormalizeDOI lowercases, so path-escape of lower form.
		if gotPath != "/cn/article/doi/"+url.PathEscape("10.11884/hplpb202638.260136") {
			t.Fatalf("path = %q", gotPath)
		}
	}
	if work.DOI != "10.11884/hplpb202638.260136" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.11884/hplpb202638.260136" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "脉冲功率技术研究进展" {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.ExternalIDs[domain.ProviderHPLPB] != "a1b2c3d4-e5f6-7890-abcd-ef1234567890" {
		t.Fatalf("external = %#v", work.ExternalIDs)
	}
	rec := work.ProviderRecords[0]
	if rec.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("detail rights = %q want open_license (CC BY 3.0)", rec.Rights.Access)
	}
	if rec.Rights.License != "CC BY 3.0" {
		t.Fatalf("license = %q", rec.Rights.License)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	if cand.Confidence != 0.95 {
		t.Fatalf("confidence = %v", cand.Confidence)
	}
	if cand.Auth != domain.AuthNone || cand.Version != domain.VersionPublished {
		t.Fatalf("candidate = %#v", cand)
	}
	if !strings.Contains(cand.URL, "pdf/preview") {
		t.Fatalf("pdf url = %q", cand.URL)
	}
	if cand.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("candidate rights = %q", cand.Rights.Access)
	}
	if !strings.HasPrefix(cand.LandingPageURL, server.URL) {
		t.Fatalf("landing = %q", cand.LandingPageURL)
	}
}

func TestParseDetailFreeToReadWithoutCC(t *testing.T) {
	t.Parallel()
	html := []byte(`<!DOCTYPE html><html><head>
<meta name="citation_doi" content="10.11884/HPLPB202638.260136">
<meta name="citation_title" content="T">
<meta name="citation_pdf_url" content="https://www.hplpb.com.cn/cn/article/pdf/preview/10.11884/HPLPB202638.260136.pdf">
<meta name="dc.rights" content="All rights reserved">
</head><body></body></html>`)
	work, err := ParseDetail(html, "https://www.hplpb.com.cn/cn/article/doi/10.11884/hplpb202638.260136", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("access = %q", work.ProviderRecords[0].Rights.Access)
	}
}

func TestParseDetailUnknownWithoutPDF(t *testing.T) {
	t.Parallel()
	html := []byte(`<!DOCTYPE html><html><head>
<meta name="citation_doi" content="10.11884/HPLPB202638.260136">
<meta name="citation_title" content="T">
<meta name="dc.rights" content="All rights reserved">
</head><body></body></html>`)
	work, err := ParseDetail(html, "https://www.hplpb.com.cn/x", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("access = %q", work.ProviderRecords[0].Rights.Access)
	}
}

func TestGetByDOIInvalidArgument(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.hplpb.com.cn", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestCheckPDFAccessFixture(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotQuery  string
		gotCT     string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotCT = r.Header.Get("Content-Type")
		w.Header().Set("Content-Type", "text/plain;charset=UTF-8")
		_, _ = w.Write(readFixture(t, "check_pdf.json"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	allowed, doi, err := client.CheckPDFAccess(context.Background(), "a1b2c3d4-e5f6-7890-abcd-ef1234567890")
	if err != nil {
		t.Fatal(err)
	}
	if !allowed {
		t.Fatal("expected allowed")
	}
	if doi != "10.11884/hplpb202638.260136" {
		t.Fatalf("doi = %q", doi)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != "/article/checkArticlePdf" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "id=a1b2c3d4-e5f6-7890-abcd-ef1234567890" {
		t.Fatalf("query = %q", gotQuery)
	}
	if !strings.Contains(gotCT, "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q", gotCT)
	}
}

func TestCheckPDFAccessEmptyID(t *testing.T) {
	t.Parallel()
	client, err := New("https://www.hplpb.com.cn", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.CheckPDFAccess(context.Background(), "  ")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestCheckPDFAccessBoolFields(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":true,"access":false,"doi":"10.11884/HPLPB202638.260136","code":null}`))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	allowed, doi, err := client.CheckPDFAccess(context.Background(), "id-1")
	if err != nil {
		t.Fatal(err)
	}
	// result true OR access true
	if !allowed {
		t.Fatal("result=true should allow")
	}
	if doi != "10.11884/hplpb202638.260136" {
		t.Fatalf("doi = %q", doi)
	}
}

func TestChallengeCaptcha(t *testing.T) {
	t.Parallel()
	challenge := []byte(`<!DOCTYPE html><html><body>Access Verification 验证码 captcha</body></html>`)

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
	_, err = client.GetByDOI(context.Background(), "10.11884/HPLPB202638.260136")
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("detail captcha code = %s err=%v", apperr.CodeOf(err), err)
	}

	_, err = ParseSearch(challenge, "https://www.hplpb.com.cn", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("ParseSearch captcha code = %s", apperr.CodeOf(err))
	}
	_, err = ParseDetail(challenge, "https://www.hplpb.com.cn/x", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("ParseDetail captcha code = %s", apperr.CodeOf(err))
	}
}

func TestParseSearchMalformedTrailingOversized(t *testing.T) {
	t.Parallel()

	_, err := ParseSearch([]byte(`{"result":`), "https://www.hplpb.com.cn", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("malformed code = %s err=%v", apperr.CodeOf(err), err)
	}

	_, err = ParseSearch([]byte(`{"result":"success","data":{"pagerFilter":{"currentpage":1,"maxresult":10,"totalpage":1,"totalrecord":0,"records":[]},"sortField":{}}}{"x":1}`), "https://www.hplpb.com.cn", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("trailing code = %s err=%v", apperr.CodeOf(err), err)
	}
	if err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("expected trailing error, got %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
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
	for _, name := range []string{"search.json", "detail.html", "check_pdf.json"} {
		if len(readFixture(t, name)) == 0 {
			t.Fatalf("empty fixture %s", name)
		}
	}
}

func TestSearchYearAndOAPostFilter(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(readFixture(t, "search.json"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:    "功率",
		FromYear: 2020,
		ToYear:   2025,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 0 {
		t.Fatalf("year post-filter should drop 2026 work, got %d", len(page.Works))
	}

	page, err = client.Search(context.Background(), provider.SearchRequest{
		Query:          "功率",
		OpenAccessOnly: true,
		FromYear:       2026,
		ToYear:         2026,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("OA+year keep = %d", len(page.Works))
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
