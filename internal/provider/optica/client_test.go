package optica

import (
	"context"
	"encoding/json"
	"io"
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
	"academic-search/internal/provider"
)

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// internal/provider/optica -> repo root
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	return filepath.Join(root, "testdata", "platform", "optica", name)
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
	if _, err := New("ftp://opg.optica.org", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://opg.optica.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderOptica {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchRequestEnvelopeHeadersCursorJournal(t *testing.T) {
	t.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotHeader http.Header
		gotBody   []byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		gotBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(readFixture(t, "search.json"))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:      "mode-locked fiber",
		Authors:    []string{"Fixture Author E", "  ", "Fixture Author F"},
		VenueISSNs: []string{"0146-9592", "1539-4794"}, // same journal code
		FromYear:   2020,
		ToYear:     2024,
		Limit:      0,
		Cursor:     "10",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != "/search_wrapper.cfm" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotHeader.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", gotHeader.Get("User-Agent"))
	}
	if gotHeader.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", gotHeader.Get("Content-Type"))
	}
	if gotHeader.Get("Accept") != "application/json" {
		t.Fatalf("Accept = %q", gotHeader.Get("Accept"))
	}

	var envelope searchEnvelope
	if err := json.Unmarshal(gotBody, &envelope); err != nil {
		t.Fatalf("unmarshal request: %v body=%s", err, gotBody)
	}
	entries := map[string]string{}
	for _, e := range envelope.Map.Children.Entry {
		entries[e.Key] = e.Value
	}
	if entries["query-text"] != "mode-locked fiber" {
		t.Fatalf("query-text = %q", entries["query-text"])
	}
	if entries["start-value"] != "10" {
		t.Fatalf("start-value = %q", entries["start-value"])
	}
	if entries["num-results"] != "25" {
		t.Fatalf("num-results default = %q", entries["num-results"])
	}
	if entries["sort-by"] != "date" {
		t.Fatalf("sort-by = %q", entries["sort-by"])
	}
	if entries["journal"] != "optics-letters" {
		t.Fatalf("journal = %q", entries["journal"])
	}
	if entries["search-in-journals"] != "optics-letters" {
		t.Fatalf("search-in-journals = %q", entries["search-in-journals"])
	}
	if entries["authors"] != "Fixture Author E; Fixture Author F" {
		t.Fatalf("authors = %q", entries["authors"])
	}
	if entries["years-between"] != "2020-2024" {
		t.Fatalf("years-between = %q", entries["years-between"])
	}
}

func TestSearchJournalMappingAndMultiCodeReject(t *testing.T) {
	t.Parallel()

	cases := []struct {
		issn string
		code string
	}{
		{"1094-4087", "optics-express"},
		{"2327-9125", "photonics-research"},
		{"1559-128X", "applied-optics"},
		{"2155-3165", "applied-optics"},
		{"0003-6935", "applied-optics"},
		{"1539-4522", "applied-optics"},
		{"2334-2536", "optica"},
		{"1084-7529", "josaa"},
		{"1520-8532", "josaa"},
		{"0740-3232", "josaa"},
		{"0740-3224", "josab"},
		{"1520-8540", "josab"},
		{"1671-7694", "chinese-optics-letters"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.issn, func(t *testing.T) {
			t.Parallel()
			var gotCode string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var envelope searchEnvelope
				_ = json.Unmarshal(body, &envelope)
				for _, e := range envelope.Map.Children.Entry {
					if e.Key == "journal" {
						gotCode = e.Value
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"response":{"total":0,"start":0,"page-length":10,"result":[]}}`))
			}))
			defer server.Close()

			client, err := New(server.URL, server.Client(), "ua")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Search(context.Background(), provider.SearchRequest{
				VenueISSNs: []string{tc.issn},
			}); err != nil {
				t.Fatal(err)
			}
			if gotCode != tc.code {
				t.Fatalf("journal = %q want %q", gotCode, tc.code)
			}
		})
	}

	client, err := New("https://opg.optica.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{
		VenueISSNs: []string{"0146-9592", "1094-4087"},
	})
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("multi journal code error = %v code=%s", err, apperr.CodeOf(err))
	}
}

func TestSearchCursorClampAndInvalid(t *testing.T) {
	t.Parallel()

	client, err := New("https://opg.optica.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	for _, cur := range []string{"-1", "1.5", "abc", "1e2", " 2", "2 ", "+3"} {
		_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("cursor %q code = %s err=%v", cur, apperr.CodeOf(err), err)
		}
	}

	var startValue string
	var numResults string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var envelope searchEnvelope
		_ = json.Unmarshal(body, &envelope)
		for _, e := range envelope.Map.Children.Entry {
			switch e.Key {
			case "start-value":
				startValue = e.Value
			case "num-results":
				numResults = e.Value
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response":{"total":0,"start":0,"page-length":0,"result":[]}}`))
	}))
	defer server.Close()

	client, err = New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Limit: 250, Cursor: ""}); err != nil {
		t.Fatal(err)
	}
	if startValue != "0" {
		t.Fatalf("default start-value = %q", startValue)
	}
	if numResults != "100" {
		t.Fatalf("clamped num-results = %q", numResults)
	}
}

func TestParseSearchFixtureWorkCandidateRightsPagination(t *testing.T) {
	t.Parallel()

	data := readFixture(t, "search.json")
	retrievedAt := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	page, err := ParseSearch(data, "https://opg.optica.org", retrievedAt)
	if err != nil {
		t.Fatal(err)
	}
	// fixture: total=1, start=1, page-length=10 => no next page
	if page.NextCursor != "" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	work := page.Works[0]
	if work.DOI != "10.1364/ol.fixture.000001" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1364/ol.fixture.000001" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "Mode-locked fiber laser for high-resolution sensing" {
		t.Fatalf("title = %q", work.Title)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Fixture Author E" || work.Authors[1].Name != "Fixture Author F" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.Abstract == "" {
		t.Fatal("abstract empty")
	}
	if work.Year != 2024 {
		t.Fatalf("year = %d", work.Year)
	}
	if work.CitationCount != 3 {
		t.Fatalf("citations = %d", work.CitationCount)
	}
	if work.ExternalIDs[domain.ProviderOptica] != "ol-fixture-000001" {
		t.Fatalf("external id = %#v", work.ExternalIDs)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("provider records = %d", len(work.ProviderRecords))
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderOptica || rec.OriginalID != "ol-fixture-000001" {
		t.Fatalf("record = %#v", rec)
	}
	if rec.SourceURL != "https://opg.optica.org/ol/abstract.cfm?uri=ol-fixture-000001" {
		t.Fatalf("landing = %q", rec.SourceURL)
	}
	if rec.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("rights access = %q", rec.Rights.Access)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must never invent open_license from access=open")
	}
	if work.Provenance["title"] == nil || work.Provenance["doi"] == nil {
		t.Fatalf("provenance missing: %#v", work.Provenance)
	}

	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %d", len(work.FullTextCandidates))
	}
	cand := work.FullTextCandidates[0]
	wantURL := "https://opg.optica.org/optics-letters/viewmedia.cfm?URI=ol-fixture-000001&seq=0"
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
	if cand.Confidence != 0.7 {
		t.Fatalf("confidence = %v", cand.Confidence)
	}
	if cand.MIMEType != "application/pdf" {
		t.Fatalf("mime = %q", cand.MIMEType)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidate rights = %q", cand.Rights.Access)
	}
	if cand.Provider != domain.ProviderOptica {
		t.Fatalf("candidate provider = %q", cand.Provider)
	}
}

func TestParseSearchAllowsChallengeWordsInsideJSON(t *testing.T) {
	t.Parallel()
	page, err := ParseSearch([]byte(`{"response":{"total":1,"start":0,"page-length":1,"result":[{"data":{"title":"CAPTCHA detection study"}}]}}`), "https://opg.optica.org", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 || page.Works[0].Title != "CAPTCHA detection study" {
		t.Fatalf("page = %#v", page)
	}
}

func TestParseSearchPaginationNextCursor(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"response":{"total":25,"start":0,"page-length":10,"result":[]}}`)
	page, err := ParseSearch(raw, "https://opg.optica.org", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "10" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}

	raw = []byte(`{"response":{"total":10,"start":0,"page-length":10,"result":[]}}`)
	page, err = ParseSearch(raw, "https://opg.optica.org", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" {
		t.Fatalf("NextCursor at end = %q", page.NextCursor)
	}
}

func TestParseSearchNonOpenAccessRights(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"response":{"total":1,"start":0,"page-length":1,"result":[{"data":{
		"title":"Sub",
		"author":"A",
		"name":"Applied Optics",
		"doi":"10.1364/AO.fixture.000002",
		"access":"subscription",
		"imgUri":"ao-fixture-000002",
		"path":"/ao/abstract.cfm?uri=ao-fixture-000002",
		"has-pdf":true,
		"abstracts":"",
		"years":"2023",
		"citations":0
	}}]}}`)
	page, err := ParseSearch(raw, "https://opg.optica.org", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if page.Works[0].ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("access = %q", page.Works[0].ProviderRecords[0].Rights.Access)
	}
	cand := page.Works[0].FullTextCandidates[0]
	if !strings.Contains(cand.URL, "/applied-optics/viewmedia.cfm?URI=ao-fixture-000002&seq=0") {
		t.Fatalf("candidate URL = %q", cand.URL)
	}
	if cand.Rights.Access != domain.AccessUnknown {
		t.Fatalf("candidate access = %q", cand.Rights.Access)
	}
}

func TestSearchCaptchaHTML(t *testing.T) {
	t.Parallel()

	captcha := readFixture(t, "captcha.html")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(captcha)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}

	// Challenge body with 200 still captcha.
	server200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(captcha)
	}))
	defer server200.Close()
	client, err = New(server200.URL, server200.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("200 challenge code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestParseSearchCaptchaFixture(t *testing.T) {
	t.Parallel()
	_, err := ParseSearch(readFixture(t, "captcha.html"), "https://opg.optica.org", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeCaptcha {
		t.Fatalf("code = %s err=%v", apperr.CodeOf(err), err)
	}
}

func TestClassifyPDFResponse(t *testing.T) {
	t.Parallel()

	captcha := readFixture(t, "captcha.html")

	if err := ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("%PDF-1.7\n")); err != nil {
		t.Fatalf("valid pdf: %v", err)
	}
	// Leading whitespace before magic is still accepted.
	if err := ClassifyPDFResponse(http.StatusOK, "application/octet-stream", []byte("\n%PDF-1.4")); err != nil {
		t.Fatalf("whitespace pdf: %v", err)
	}

	if apperr.CodeOf(ClassifyPDFResponse(http.StatusAccepted, "text/html", captcha)) != apperr.CodeCaptcha {
		t.Fatal("202 captcha")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "text/html", captcha)) != apperr.CodeCaptcha {
		t.Fatal("challenge captcha")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusForbidden, "application/pdf", []byte("%PDF-1.7"))) != apperr.CodeProviderUnavailable {
		t.Fatal("non-2xx")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "text/html", []byte("<html><body>not challenge</body></html>"))) != apperr.CodeNotPDF {
		t.Fatal("html not pdf")
	}
	if apperr.CodeOf(ClassifyPDFResponse(http.StatusOK, "application/pdf", []byte("not a pdf"))) != apperr.CodeNotPDF {
		t.Fatal("missing magic")
	}
}

func TestParseSearchMalformedTrailingOversized(t *testing.T) {
	t.Parallel()

	_, err := ParseSearch([]byte(`{"response":`), "https://opg.optica.org", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("malformed code = %s err=%v", apperr.CodeOf(err), err)
	}

	// Two top-level JSON values.
	_, err = ParseSearch([]byte(`{"response":{"total":0,"start":0,"page-length":0,"result":[]}}{"x":1}`), "https://opg.optica.org", time.Now().UTC())
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("trailing code = %s err=%v", apperr.CodeOf(err), err)
	}
	if err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("expected trailing error, got %v", err)
	}

	// Oversized body via Search path.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// maxResponseBytes + 1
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

func TestSearchUsesFixtureEndToEnd(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(readFixture(t, "search.json"))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "ua")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "laser"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	// Absolute URLs must use the client base (test server), not production host.
	if !strings.HasPrefix(page.Works[0].ProviderRecords[0].SourceURL, server.URL) {
		t.Fatalf("landing = %q", page.Works[0].ProviderRecords[0].SourceURL)
	}
	if !strings.Contains(page.Works[0].FullTextCandidates[0].URL, "/optics-letters/viewmedia.cfm?URI=ol-fixture-000001&seq=0") {
		t.Fatalf("pdf = %q", page.Works[0].FullTextCandidates[0].URL)
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
