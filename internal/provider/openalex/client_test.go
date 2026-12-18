package openalex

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
	client, err := New("https://api.openalex.org", nil, "ua", "key")
	if err != nil {
		t.Fatal(err)
	}
	if client.Name() != domain.ProviderOpenAlex {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchBuildsQueryFilterCursorAPIKeyAndLimit(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"meta":{"next_cursor":"CURSOR-NEXT"},"results":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test", "secret-key")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:          "photonics",
		Sort:           "citations",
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
	if page.NextCursor != "CURSOR-NEXT" {
		t.Fatalf("NextCursor = %q", page.NextCursor)
	}
	if got == nil {
		t.Fatal("request not captured")
	}
	if got.URL.Path != "/works" {
		t.Fatalf("path = %q", got.URL.Path)
	}
	q := got.URL.Query()
	if q.Get("search") != "photonics" || q.Get("sort") != "cited_by_count:desc" {
		t.Fatalf("search = %q", q.Get("search"))
	}
	if q.Get("per-page") != "25" {
		t.Fatalf("per-page default = %q", q.Get("per-page"))
	}
	if q.Get("cursor") != "*" {
		t.Fatalf("cursor default = %q", q.Get("cursor"))
	}
	if q.Get("api_key") != "secret-key" {
		t.Fatalf("api_key = %q", q.Get("api_key"))
	}
	wantFilter := "raw_author_name.search:Ada AND Lovelace,primary_location.source.issn:0146-9592|2327-9125|0146-9592,from_publication_date:2019-01-01,to_publication_date:2021-12-31,is_oa:true"
	if q.Get("filter") != wantFilter {
		t.Fatalf("filter = %q, want %q", q.Get("filter"), wantFilter)
	}
}

func TestSearchClampsPerPageAndPreservesCursor(t *testing.T) {
	var perPage, cursor string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		perPage = r.URL.Query().Get("per-page")
		cursor = r.URL.Query().Get("cursor")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"meta":{},"results":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Limit: 500, Cursor: "abc"}); err != nil {
		t.Fatal(err)
	}
	if perPage != "100" {
		t.Fatalf("per-page clamp = %q", perPage)
	}
	if cursor != "abc" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestSearchOmitsAPIKeyWhenEmpty(t *testing.T) {
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Query: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["api_key"]; ok {
		t.Fatalf("api_key should be omitted, got %q", got.Get("api_key"))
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
		"meta": map[string]any{"next_cursor": "n1"},
		"results": []any{
			map[string]any{
				"id":               "https://openalex.org/W1234567890",
				"doi":              "https://doi.org/10.1000/ABC.1",
				"display_name":     "  First Title  ",
				"title":            "ignored title",
				"publication_year": 2019,
				"cited_by_count":   42,
				"ids": map[string]any{
					"openalex": "https://openalex.org/W1234567890",
					"doi":      "https://doi.org/10.1000/ABC.1",
				},
				"abstract_inverted_index": map[string]any{
					"world": []any{2},
					"Hello": []any{0},
					"brave": []any{1},
					"skip":  []any{-1},
				},
				"authorships": []any{
					map[string]any{
						"author": map[string]any{
							"display_name": "Ada Lovelace",
							"orcid":        "https://orcid.org/0000-0002-1825-0097",
						},
					},
					map[string]any{
						"author": map[string]any{
							"display_name": "Grace Hopper",
							"orcid":        "",
						},
					},
				},
				"primary_location": map[string]any{
					"source":           map[string]any{"display_name": "ACS Nano"},
					"is_oa":            false,
					"landing_page_url": "https://example.com/landing",
					"pdf_url":          "https://example.com/primary.pdf",
					"license":          "",
					"version":          "publishedVersion",
				},
				"best_oa_location": map[string]any{
					"is_oa":            true,
					"landing_page_url": "https://example.com/oa-landing",
					"pdf_url":          "https://example.com/oa.pdf",
					"license":          "cc-by",
					"version":          "acceptedVersion",
				},
				"open_access": map[string]any{
					"is_oa":     true,
					"oa_status": "gold",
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
	if page.NextCursor != "n1" || len(page.Works) != 1 {
		t.Fatalf("page = %+v", page)
	}
	work := page.Works[0]
	if work.DOI != "10.1000/abc.1" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1000/abc.1" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.ExternalIDs[domain.ProviderOpenAlex] != "W1234567890" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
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
	if work.Abstract != "Hello brave world" {
		t.Fatalf("Abstract = %q", work.Abstract)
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
	if rec.Provider != domain.ProviderOpenAlex {
		t.Fatalf("provider = %q", rec.Provider)
	}
	if rec.OriginalID != "W1234567890" {
		t.Fatalf("OriginalID = %q", rec.OriginalID)
	}
	if rec.SourceURL != "https://openalex.org/W1234567890" {
		t.Fatalf("SourceURL = %q", rec.SourceURL)
	}
	if rec.RetrievedAt.IsZero() || rec.RetrievedAt.Location() != time.UTC {
		t.Fatalf("RetrievedAt = %v", rec.RetrievedAt)
	}
	if rec.Rights.Access != domain.AccessOpenLicense || rec.Rights.License != "cc-by" {
		t.Fatalf("rights = %#v", rec.Rights)
	}
	for _, field := range []string{"doi", "title", "authors", "abstract", "year", "citation_count"} {
		src, ok := work.Provenance[field]
		if !ok || len(src) != 1 {
			t.Fatalf("provenance[%s] = %#v", field, work.Provenance[field])
		}
		if src[0].Provider != domain.ProviderOpenAlex || src[0].RecordID != rec.OriginalID {
			t.Fatalf("provenance[%s] source = %#v", field, src[0])
		}
	}
	if len(work.FullTextCandidates) != 2 {
		t.Fatalf("FullTextCandidates = %#v", work.FullTextCandidates)
	}
	// Primary first, then best OA (different URLs).
	primary := work.FullTextCandidates[0]
	if primary.URL != "https://example.com/primary.pdf" || primary.Confidence != 0.7 {
		t.Fatalf("primary candidate = %#v", primary)
	}
	if primary.Version != domain.VersionPublished {
		t.Fatalf("primary version = %q", primary.Version)
	}
	if primary.Auth != domain.AuthNone {
		t.Fatalf("primary auth = %q", primary.Auth)
	}
	best := work.FullTextCandidates[1]
	if best.URL != "https://example.com/oa.pdf" || best.Confidence != 0.9 {
		t.Fatalf("best OA candidate = %#v", best)
	}
	if best.Version != domain.VersionAccepted {
		t.Fatalf("best version = %q", best.Version)
	}
	if best.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("best rights = %#v", best.Rights)
	}
}

func TestMapWorkWithoutDOIUsesOpenAlexID(t *testing.T) {
	work := mapWork(openalexWork{
		ID:          "https://openalex.org/W999",
		DisplayName: "No DOI Paper",
		IDs:         openalexIDs{OpenAlex: "https://openalex.org/W999"},
	}, time.Now().UTC())
	if work.ID != "openalex:W999" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.DOI != "" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ExternalIDs[domain.ProviderOpenAlex] != "W999" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
}

func TestRightsDistinctionOAWithoutLicense(t *testing.T) {
	work := mapWork(openalexWork{
		ID:  "https://openalex.org/W1",
		DOI: "10.1000/free",
		OpenAccess: openalexOpenAccess{
			IsOA: true,
		},
		PrimaryLocation: &openalexLocation{
			IsOA:           true,
			LandingPageURL: "https://example.com/article",
			// no pdf_url, no license
			Version: "publishedVersion",
		},
	}, time.Now().UTC())

	if work.ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("record rights = %#v", work.ProviderRecords[0].Rights)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.URL != "" || cand.LandingPageURL != "https://example.com/article" {
		t.Fatalf("landing-only candidate = %#v", cand)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidate access = %q", cand.Rights.Access)
	}
}

func TestIsOADoesNotImplyOpenLicense(t *testing.T) {
	work := mapWork(openalexWork{
		ID: "https://openalex.org/W2",
		OpenAccess: openalexOpenAccess{
			IsOA: true,
		},
		BestOALocation: &openalexLocation{
			IsOA:    true,
			PDFURL:  "https://example.com/file.pdf",
			License: "publisher-specific",
			Version: "publishedVersion",
		},
	}, time.Now().UTC())
	if work.ProviderRecords[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("unrecognized license with is_oa must not be open_license: %#v", work.ProviderRecords[0].Rights)
	}
	if work.FullTextCandidates[0].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidate rights = %#v", work.FullTextCandidates[0].Rights)
	}
}

func TestRepositoryPDFBeyondBestLocationAndPerCopyRights(t *testing.T) {
	var record openalexWork
	if err := json.Unmarshal([]byte(`{
		"primary_location":{"pdf_url":"https://journal.test/p.pdf","is_oa":false},
		"best_oa_location":{"landing_page_url":"https://journal.test/p","is_oa":true,"license":"cc-by"},
		"locations":[
			{"pdf_url":"https://arxiv.org/pdf/1403.6180","is_oa":true,"version":"submittedVersion"},
			{"pdf_url":"https://arxiv.org/pdf/1403.6180","is_oa":true},
			{"landing_page_url":"https://index.test/", "is_oa":false}
		],
		"open_access":{"is_oa":true,"oa_url":"https://repo.test/Manuscript.pdf?download=1"}
	}`), &record); err != nil {
		t.Fatal(err)
	}
	c := mapWork(record, time.Now()).FullTextCandidates
	if len(c) != 4 || c[0].Rights.Access != domain.AccessUnknown || c[1].ArtifactKind != domain.ArtifactLanding ||
		c[2].Version != domain.VersionPreprint || c[2].Rights.Access != domain.AccessFreeToRead || c[3].URL != record.OpenAccess.OAURL {
		t.Fatalf("candidates=%+v", c)
	}
}

func TestCandidateDedupePrefersBestOA(t *testing.T) {
	work := mapWork(openalexWork{
		ID: "https://openalex.org/W3",
		PrimaryLocation: &openalexLocation{
			PDFURL:  "https://example.com/same.pdf",
			Version: "publishedVersion",
		},
		BestOALocation: &openalexLocation{
			IsOA:    true,
			PDFURL:  "https://example.com/same.pdf",
			License: "cc-by-4.0",
			Version: "acceptedVersion",
		},
	}, time.Now().UTC())
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("expected dedupe, got %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.Confidence != 0.9 {
		t.Fatalf("confidence = %v, want best OA 0.9", cand.Confidence)
	}
	if cand.Version != domain.VersionAccepted {
		t.Fatalf("version = %q", cand.Version)
	}
	if cand.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("rights = %#v", cand.Rights)
	}
}

func TestGetByDOIPathAPIKeyAndMapping(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id": "https://openalex.org/W55",
			"doi": "https://doi.org/10.1000/XyZ",
			"display_name": "Detail Title",
			"publication_year": 2018,
			"cited_by_count": 3,
			"ids": {"openalex": "https://openalex.org/W55"},
			"authorships": [{"author":{"display_name":"A B","orcid":"http://orcid.org/0000-0001-2345-6789"}}],
			"primary_location": {
				"landing_page_url": "https://ex.com/landing",
				"pdf_url": "https://ex.com/a.pdf",
				"version": "submittedVersion"
			},
			"open_access": {"is_oa": false}
		}`)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "ua", "k")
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
	wantPath := "/works/" + url.PathEscape("https://doi.org/10.1000/xyz")
	if got.URL.EscapedPath() != wantPath && !strings.Contains(got.URL.RequestURI(), url.PathEscape("https://doi.org/10.1000/xyz")) {
		// Accept decoded path forms from httptest as well.
		if !strings.Contains(got.URL.Path, "doi.org") {
			t.Fatalf("path = %q escaped=%q requestURI=%q", got.URL.Path, got.URL.EscapedPath(), got.URL.RequestURI())
		}
	}
	if got.URL.Query().Get("api_key") != "k" {
		t.Fatalf("api_key = %q", got.URL.Query().Get("api_key"))
	}
	if work.DOI != "10.1000/xyz" || work.Title != "Detail Title" || work.Year != 2018 {
		t.Fatalf("work = %+v", work)
	}
	if work.ExternalIDs[domain.ProviderOpenAlex] != "W55" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
	if work.Authors[0].ORCID != "0000-0001-2345-6789" {
		t.Fatalf("orcid = %q", work.Authors[0].ORCID)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %#v", work.FullTextCandidates)
	}
	if work.FullTextCandidates[0].Version != domain.VersionPreprint {
		t.Fatalf("version = %q", work.FullTextCandidates[0].Version)
	}
	if work.FullTextCandidates[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("access should remain unknown without license/is_oa, got %q", work.FullTextCandidates[0].Rights.Access)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("record rights = %#v", work.ProviderRecords[0].Rights)
	}
}

func TestGetByDOIInvalidArgument(t *testing.T) {
	client, err := New("https://api.openalex.org", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByDOI(context.Background(), "not-a-doi")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %q, err=%v", apperr.CodeOf(err), err)
	}
}

func TestGetByID(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{"id":"https://openalex.org/W123","display_name":"By ID"}`)
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	work, err := client.GetByID(context.Background(), "https://openalex.org/W123")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/works/W123" || work.ID != "openalex:W123" {
		t.Fatalf("path=%q work=%#v", path, work)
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

func TestTemporaryAnonymousPauseIsNotAnEmptyPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Anonymous search is paused while the search cluster recovers. key=do-not-echo"}`, http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client, _ := New(srv.URL, srv.Client(), "", "")
	_, err := client.Search(t.Context(), provider.SearchRequest{Query: "cryocooler"})
	if apperr.CodeOf(err) != apperr.CodeAnonymousSearchPaused || strings.Contains(err.Error(), "do-not-echo") {
		t.Fatalf("unexpected upstream error: %v", err)
	}
}

func TestRedactAPIKey(t *testing.T) {
	err := redactAPIKey(errors.New("request https://api.openalex.org/works?api_key=super-secret&search=x failed"))
	if strings.Contains(err.Error(), "super-secret") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("redacted error = %q", err)
	}
}

func TestMalformedAndTrailingJSON(t *testing.T) {
	t.Run("malformed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":`))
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
		if !strings.Contains(err.Error(), "openalex search") {
			t.Fatalf("expected wrapped decode error, got %v", err)
		}
	})

	t.Run("trailing", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[]}{"extra":true}`))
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

func TestReconstructAbstract(t *testing.T) {
	got := reconstructAbstract(map[string][]int{
		"c": {2, 4},
		"a": {0},
		"b": {1, 3},
		"x": {-5},
	})
	if got != "a b c b c" {
		t.Fatalf("abstract = %q", got)
	}
	if reconstructAbstract(nil) != "" {
		t.Fatal("nil index")
	}
	if got := reconstructAbstract(map[string][]int{"bounded": {1_000_000_000}}); got != "bounded" {
		t.Fatalf("sparse abstract = %q", got)
	}
}

func TestClampPerPage(t *testing.T) {
	if clampPerPage(0) != 25 || clampPerPage(-3) != 25 {
		t.Fatal("default per-page")
	}
	if clampPerPage(10) != 10 {
		t.Fatal("pass through")
	}
	if clampPerPage(101) != 100 {
		t.Fatal("upper clamp")
	}
}

func TestMapVersion(t *testing.T) {
	if mapVersion("publishedVersion") != domain.VersionPublished {
		t.Fatal("published")
	}
	if mapVersion("acceptedVersion") != domain.VersionAccepted {
		t.Fatal("accepted")
	}
	if mapVersion("submittedVersion") != domain.VersionPreprint {
		t.Fatal("submitted")
	}
	if mapVersion("other") != domain.VersionUnknown {
		t.Fatal("unknown")
	}
}

func TestExtractOpenAlexWorkID(t *testing.T) {
	if extractOpenAlexWorkID("https://openalex.org/W123") != "W123" {
		t.Fatal("url form")
	}
	if extractOpenAlexWorkID("w99") != "W99" {
		t.Fatal("bare lower")
	}
	if extractOpenAlexWorkID("https://doi.org/10.1/x") != "" {
		t.Fatal("non-work id")
	}
}
