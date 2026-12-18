package crossref

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestNewRequiresValidBaseURL(t *testing.T) {
	if _, err := New("://bad", nil, "", ""); err == nil {
		t.Fatal("expected invalid base URL error")
	}
}

func TestName(t *testing.T) {
	client, err := New("https://api.crossref.org", nil, "ua", "a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	if client.Name() != domain.ProviderCrossref {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchBuildsQueryFiltersMailtoAndCursor(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"next-cursor":"CURSOR-NEXT","items":[]}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test", "polite@example.com")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:          "photonics",
		Authors:        []string{"Ada", "Lovelace"},
		VenueISSNs:     []string{"0146-9592", "2327-9125", "not-an-issn", "0146-9592"},
		FromYear:       2019,
		ToYear:         2021,
		OpenAccessOnly: true,
		Limit:          0,
		Cursor:         "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}
	if got == nil {
		t.Fatal("request not captured")
	}
	if got.URL.Path != "/works" {
		t.Fatalf("path = %q", got.URL.Path)
	}
	q := got.URL.Query()
	if q.Get("query") != "photonics" {
		t.Fatalf("query = %q", q.Get("query"))
	}
	if q.Get("query.author") != "Ada Lovelace" {
		t.Fatalf("query.author = %q", q.Get("query.author"))
	}
	if q.Get("rows") != "25" {
		t.Fatalf("rows default = %q", q.Get("rows"))
	}
	if q.Get("cursor") != "*" {
		t.Fatalf("cursor default = %q", q.Get("cursor"))
	}
	if q.Get("mailto") != "polite@example.com" {
		t.Fatalf("mailto = %q", q.Get("mailto"))
	}
	wantFilter := "issn:0146-9592,issn:2327-9125,issn:0146-9592,from-pub-date:2019-01-01,until-pub-date:2021-12-31,has-license:true"
	if q.Get("filter") != wantFilter {
		t.Fatalf("filter = %q, want %q", q.Get("filter"), wantFilter)
	}
}

func TestSearchClampsRowsAndPreservesCursor(t *testing.T) {
	var rows, cursor string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows = r.URL.Query().Get("rows")
		cursor = r.URL.Query().Get("cursor")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"items":[]}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Limit: 5000, Cursor: "abc"}); err != nil {
		t.Fatal(err)
	}
	if rows != "1000" {
		t.Fatalf("rows clamp = %q", rows)
	}
	if cursor != "abc" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestSearchCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Search(ctx, provider.SearchRequest{Query: "x"})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("code = %q", apperr.CodeOf(err))
	}
}

func TestSearchMapsWorkFields(t *testing.T) {
	payload := map[string]any{
		"message": map[string]any{
			"next-cursor": "n1",
			"items": []any{
				map[string]any{
					"DOI":             "https://doi.org/10.1000/ABC.1",
					"URL":             "https://api.crossref.org/works/10.1000/abc.1",
					"title":           []string{"", "  First Title  ", "ignored"},
					"container-title": []string{"", "  ACS Nano  "},
					"author": []any{
						map[string]any{
							"given":  "Ada",
							"family": "Lovelace",
							"ORCID":  "https://orcid.org/0000-0002-1825-0097",
						},
						map[string]any{
							"name": "Grace Hopper",
						},
					},
					"abstract": "JATS abstract",
					"published-print": map[string]any{
						"date-parts": []any{[]any{2020, 5}},
					},
					"published-online": map[string]any{
						"date-parts": []any{[]any{2019, 12, 1}},
					},
					"issued": map[string]any{
						"date-parts": []any{[]any{2021}},
					},
					"is-referenced-by-count": 42,
					"link": []any{
						map[string]any{
							"URL":                  "https://example.com/sim.pdf",
							"content-type":         "application/pdf",
							"intended-application": "similarity-checking",
						},
						map[string]any{
							"URL":                  "https://example.com/full.pdf",
							"content-type":         "application/pdf",
							"intended-application": "text-mining",
						},
						map[string]any{
							"URL":                  "https://example.com/html",
							"content-type":         "text/html",
							"intended-application": "text-mining",
						},
					},
					"license": []any{
						map[string]any{"URL": "https://creativecommons.org/licenses/by/4.0/"},
					},
				},
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" || len(page.Works) != 1 {
		t.Fatalf("page = %+v", page)
	}
	work := page.Works[0]
	if work.DOI != "10.1000/abc.1" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1000/abc.1" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "First Title" || work.VenueName != "ACS Nano" {
		t.Fatalf("title = %q, journal = %q", work.Title, work.VenueName)
	}
	if work.Year != 2019 {
		t.Fatalf("Year = %d", work.Year)
	}
	if work.CitationCount != 42 {
		t.Fatalf("CitationCount = %d", work.CitationCount)
	}
	if work.Abstract != "JATS abstract" {
		t.Fatalf("Abstract = %q", work.Abstract)
	}
	if work.ExternalIDs[domain.ProviderCrossref] != "10.1000/abc.1" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
	if len(work.Authors) != 2 {
		t.Fatalf("Authors = %#v", work.Authors)
	}
	if work.Authors[0].Name != "Ada Lovelace" || work.Authors[0].ORCID != "0000-0002-1825-0097" {
		t.Fatalf("author0 = %#v", work.Authors[0])
	}
	if work.Authors[1].Name != "Grace Hopper" {
		t.Fatalf("author1 = %#v", work.Authors[1])
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("ProviderRecords = %#v", work.ProviderRecords)
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderCrossref {
		t.Fatalf("provider = %q", rec.Provider)
	}
	if rec.OriginalID != "https://doi.org/10.1000/ABC.1" {
		t.Fatalf("OriginalID = %q", rec.OriginalID)
	}
	if rec.SourceURL != "https://api.crossref.org/works/10.1000/abc.1" {
		t.Fatalf("SourceURL = %q", rec.SourceURL)
	}
	if rec.RetrievedAt.IsZero() || rec.RetrievedAt.Location() != time.UTC {
		t.Fatalf("RetrievedAt = %v", rec.RetrievedAt)
	}
	if rec.Rights.Access != domain.AccessOpenLicense || rec.Rights.LicenseURL == "" {
		t.Fatalf("rights = %#v", rec.Rights)
	}
	for _, field := range []string{"doi", "title", "authors", "abstract", "year", "citation_count"} {
		src, ok := work.Provenance[field]
		if !ok || len(src) != 1 {
			t.Fatalf("provenance[%s] = %#v", field, work.Provenance[field])
		}
		if src[0].Provider != domain.ProviderCrossref || src[0].RecordID != rec.OriginalID {
			t.Fatalf("provenance[%s] source = %#v", field, src[0])
		}
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("FullTextCandidates = %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.URL != "https://example.com/full.pdf" {
		t.Fatalf("candidate URL = %q", cand.URL)
	}
	if cand.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("candidate access = %q", cand.Rights.Access)
	}
	if !strings.Contains(strings.ToLower(cand.MIMEType), "pdf") {
		t.Fatalf("MIMEType = %q", cand.MIMEType)
	}
}

func TestGetByDOIPathMailtoAndMapping(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"message": {
				"DOI": "10.1000/XyZ",
				"title": ["Detail Title"],
				"author": [{"given":"A","family":"B","ORCID":"http://orcid.org/0000-0001-2345-6789"}],
				"issued": {"date-parts": [[2018]]},
				"is-referenced-by-count": 3,
				"link": [{"URL":"https://ex.com/a.pdf","content-type":"application/pdf","intended-application":"unspecified"}],
				"URL": "https://doi.org/10.1000/XyZ"
			}
		}`)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua", "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByDOI(context.Background(), "https://doi.org/10.1000/XyZ")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("request missing")
	}
	// URL.Path is decoded by the server; RawPath/RequestURI preserve path-escape of '/'.
	wantEscaped := "/works/" + url.PathEscape("10.1000/xyz")
	if got.URL.EscapedPath() != wantEscaped && got.URL.RequestURI() != wantEscaped+"?mailto="+url.QueryEscape("me@example.com") {
		if !strings.Contains(got.URL.RequestURI(), url.PathEscape("10.1000/xyz")) && got.URL.Path != "/works/10.1000/xyz" {
			t.Fatalf("path = %q escaped=%q requestURI=%q", got.URL.Path, got.URL.EscapedPath(), got.URL.RequestURI())
		}
	}
	if !strings.HasPrefix(got.URL.Path, "/works/10.1000") {
		t.Fatalf("path = %q", got.URL.Path)
	}
	if got.URL.Query().Get("mailto") != "me@example.com" {
		t.Fatalf("mailto = %q", got.URL.Query().Get("mailto"))
	}
	if work.DOI != "10.1000/xyz" || work.Title != "Detail Title" || work.Year != 2018 {
		t.Fatalf("work = %+v", work)
	}
	if work.Authors[0].ORCID != "0000-0001-2345-6789" {
		t.Fatalf("orcid = %q", work.Authors[0].ORCID)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %#v", work.FullTextCandidates)
	}
	if work.FullTextCandidates[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("access should remain unknown without license, got %q", work.FullTextCandidates[0].Rights.Access)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("record rights = %#v", work.ProviderRecords[0].Rights)
	}
}

func TestGetByDOIInvalidArgument(t *testing.T) {
	client, err := New("https://api.crossref.org", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %q, err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByDOINotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "10.1000/missing")
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("code = %q, err=%v", apperr.CodeOf(err), err)
	}
}

func TestStatusErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		code   apperr.Code
	}{
		{http.StatusTooManyRequests, apperr.CodeRateLimited},
		{http.StatusUnauthorized, apperr.CodeAuthRequired},
		{http.StatusForbidden, apperr.CodeAuthRequired},
		{http.StatusBadGateway, apperr.CodeProviderUnavailable},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "nope", tc.status)
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client(), "", "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code = %q, want %q, err=%v", apperr.CodeOf(err), tc.code, err)
			}
		})
	}
}

func TestMalformedAndTrailingJSON(t *testing.T) {
	t.Run("malformed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if err == nil || apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), "decode") && !errors.Is(err, io.ErrUnexpectedEOF) {
			// message should preserve decode context
			if !strings.Contains(err.Error(), "crossref search") {
				t.Fatalf("expected wrapped decode error, got %v", err)
			}
		}
	})

	t.Run("trailing", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":{"items":[]}}{"extra":true}`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if err == nil {
			t.Fatal("expected trailing JSON error")
		}
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q", apperr.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "trailing") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCommercialLicenseDoesNotImplyOpenAccess(t *testing.T) {
	work := mapWork(crossrefWork{
		DOI:     "10.1000/licensed",
		License: []crossrefLicense{{URL: "https://publisher.example/tdm-license"}},
		Link: []crossrefLink{{
			URL:         "https://publisher.example/article.pdf",
			ContentType: "application/pdf",
		}},
	}, time.Now().UTC())

	if work.ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("commercial license marked open: %#v", work.ProviderRecords[0].Rights)
	}
	if work.ProviderRecords[0].Rights.LicenseURL == "" {
		t.Fatal("license evidence was discarded")
	}
	if len(work.FullTextCandidates) != 1 || work.FullTextCandidates[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("candidate rights = %#v", work.FullTextCandidates)
	}
}

func TestSearchSortAndAccessEvidence(t *testing.T) {
	for mode, sort := range map[string]string{"relevance": "score", "year": "published", "citations": "is-referenced-by-count"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("sort") != sort || q.Get("order") != "desc" {
					t.Errorf("sort: %v", q)
				}
				_, _ = io.WriteString(w, `{"message":{"items":[
					{"DOI":"10.1000/tdm","license":[{"URL":"https://publisher.org/terms"}]},
					{"DOI":"10.1364/oa","license":[{"URL":"https://doi.org/10.1364/OA_License_v1#VOR-OA"}]},
					{"DOI":"10.1000/cc","license":[{"URL":"https://publisher.org/terms"},{"URL":"https://creativecommons.org/licenses/by/4.0"}]}
				],"next-cursor":"more"}}`)
			}))
			defer server.Close()
			client, _ := New(server.URL, server.Client(), "", "")
			page, err := client.Search(t.Context(), provider.SearchRequest{Query: "light", Sort: mode, OpenAccessOnly: true, Limit: 3})
			if err != nil || page.Scanned != 3 || len(page.Works) != 2 || page.NextCursor != "more" || page.Works[0].ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
				t.Fatalf("page=%+v err=%v", page, err)
			}
		})
	}
}

func TestClampRows(t *testing.T) {
	if clampRows(0) != 25 || clampRows(-3) != 25 {
		t.Fatal("default rows")
	}
	if clampRows(10) != 10 {
		t.Fatal("pass through")
	}
	if clampRows(1001) != 1000 {
		t.Fatal("upper clamp")
	}
}
