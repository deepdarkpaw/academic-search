package ieee

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

const testAPIKey = "test-ieee-secret-key"

func TestNewRequiresAPIKeyAndValidBaseURL(t *testing.T) {
	t.Parallel()

	if _, err := New("://bad", nil, "ua", testAPIKey); err == nil {
		t.Fatal("expected invalid base URL error")
	}
	if _, err := New("https://ieeexploreapi.ieee.org", nil, "ua", ""); err == nil {
		t.Fatal("expected empty api key error")
	}
	if _, err := New("https://ieeexploreapi.ieee.org", nil, "ua", "   "); err == nil {
		t.Fatal("expected whitespace api key error")
	}

	_, err := New("https://ieeexploreapi.ieee.org", nil, "ua", "")
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty key code = %q err=%v", apperr.CodeOf(err), err)
	}

	client, err := New("https://ieeexploreapi.ieee.org", nil, "ua", "  "+testAPIKey+"  ")
	if err != nil {
		t.Fatal(err)
	}
	if client.apiKey != testAPIKey {
		t.Fatalf("apiKey = %q", client.apiKey)
	}
	if client.Name() != domain.ProviderIEEE {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchBuildsQueryParamsAndClamps(t *testing.T) {
	t.Parallel()

	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total_records":0,"articles":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:          "photonics",
		Authors:        []string{"Ada", " Lovelace "},
		VenueISSNs:     []string{"not-an-issn", "0146-9592", "0146-9592"},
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
	if got.URL.Path != "/api/v1/search/articles" {
		t.Fatalf("path = %q", got.URL.Path)
	}
	if got.Header.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", got.Header.Get("User-Agent"))
	}
	q := got.URL.Query()
	if q.Get("apikey") != testAPIKey {
		t.Fatalf("apikey query missing")
	}
	if q.Get("querytext") != "photonics" {
		t.Fatalf("querytext = %q", q.Get("querytext"))
	}
	if q.Get("author") != "Ada Lovelace" {
		t.Fatalf("author = %q", q.Get("author"))
	}
	if q.Get("issn") != "0146-9592" {
		t.Fatalf("issn = %q", q.Get("issn"))
	}
	if q.Get("start_year") != "2019" || q.Get("end_year") != "2021" {
		t.Fatalf("years = %q/%q", q.Get("start_year"), q.Get("end_year"))
	}
	if q.Get("open_access") != "true" {
		t.Fatalf("open_access = %q", q.Get("open_access"))
	}
	if q.Get("start_record") != "1" {
		t.Fatalf("start_record default = %q", q.Get("start_record"))
	}
	if q.Get("max_records") != "25" {
		t.Fatalf("max_records default = %q", q.Get("max_records"))
	}
}

func TestSearchRejectsMultipleDistinctISSNs(t *testing.T) {
	t.Parallel()

	client, err := New("https://ieeexploreapi.ieee.org", nil, "ua", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{
		Query:      "x",
		VenueISSNs: []string{"0146-9592", "2327-9125"},
	})
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Fatalf("api key leaked in error: %v", err)
	}
}

func TestSearchCursorParsingAndNextCursor(t *testing.T) {
	t.Parallel()

	t.Run("invalid cursor", func(t *testing.T) {
		client, err := New("https://ieeexploreapi.ieee.org", nil, "ua", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		for _, cur := range []string{"0", "-1", "1.5", "abc", "1e2", " 2"} {
			_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
			if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
				t.Fatalf("cursor %q code = %q err=%v", cur, apperr.CodeOf(err), err)
			}
		}
	})

	t.Run("clamp and next cursor", func(t *testing.T) {
		var start, max string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start = r.URL.Query().Get("start_record")
			max = r.URL.Query().Get("max_records")
			w.Header().Set("Content-Type", "application/json")
			// total 60, start 26, return 25 items => next 51
			articles := make([]any, 25)
			for i := range articles {
				articles[i] = map[string]any{"article_number": strconv.Itoa(1000 + i), "title": "T"}
			}
			body, _ := json.Marshal(map[string]any{
				"total_records": 60,
				"articles":      articles,
			})
			_, _ = w.Write(body)
		}))
		defer server.Close()

		client, err := New(server.URL, server.Client(), "", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(context.Background(), provider.SearchRequest{
			Limit:  500,
			Cursor: "26",
		})
		if err != nil {
			t.Fatal(err)
		}
		if start != "26" {
			t.Fatalf("start_record = %q", start)
		}
		if max != "200" {
			t.Fatalf("max_records clamp = %q", max)
		}
		if page.NextCursor != "51" {
			t.Fatalf("NextCursor = %q", page.NextCursor)
		}
		if len(page.Works) != 25 {
			t.Fatalf("works = %d", len(page.Works))
		}
	})

	t.Run("no next when exhausted", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_records":2,"articles":[{"article_number":"1","title":"A"},{"article_number":"2","title":"B"}]}`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(context.Background(), provider.SearchRequest{Cursor: "1", Limit: 25})
		if err != nil {
			t.Fatal(err)
		}
		if page.NextCursor != "" {
			t.Fatalf("NextCursor should be empty, got %q", page.NextCursor)
		}
	})
}

func TestSearchMapsOAWorkAndDoesNotLeakAPIKey(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"total_records": 1,
		"articles": []any{
			map[string]any{
				"article_number":     "8901234",
				"title":              "  OA Photonics  ",
				"abstract":           "An abstract",
				"publication_year":   "2020",
				"publication_title":  "IEEE Photonics Journal",
				"issn":               "1943-0655",
				"doi":                "https://doi.org/10.1109/JPHOT.2020.ABC",
				"html_url":           "https://ieeexplore.ieee.org/document/8901234",
				"pdf_url":            "https://ieeexplore.ieee.org/stampPDF/getPDF.jsp?tp=&arnumber=8901234",
				"access_type":        "Open Access",
				"citing_paper_count": 12,
				"authors": map[string]any{
					"authors": []any{
						map[string]any{
							"full_name":    "Grace Hopper",
							"first_name":   "Grace",
							"last_name":    "Hopper",
							"author_order": 2,
						},
						map[string]any{
							"full_name":    "Ada Lovelace",
							"first_name":   "Ada",
							"last_name":    "Lovelace",
							"author_order": 1,
						},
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

	client, err := New(server.URL, server.Client(), "", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Works) != 1 {
		t.Fatalf("works = %d", len(page.Works))
	}
	work := page.Works[0]
	if work.DOI != "10.1109/jphot.2020.abc" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1109/jphot.2020.abc" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "OA Photonics" {
		t.Fatalf("Title = %q", work.Title)
	}
	if work.VenueName != "IEEE Photonics Journal" || len(work.VenueISSNs) != 1 || work.VenueISSNs[0] != "1943-0655" {
		t.Fatalf("journal=%q ISSNs=%v", work.VenueName, work.VenueISSNs)
	}
	if work.Year != 2020 {
		t.Fatalf("Year = %d", work.Year)
	}
	if work.CitationCount != 12 {
		t.Fatalf("CitationCount = %d", work.CitationCount)
	}
	if work.Abstract != "An abstract" {
		t.Fatalf("Abstract = %q", work.Abstract)
	}
	if work.ExternalIDs[domain.ProviderIEEE] != "8901234" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
	if len(work.Authors) != 2 {
		t.Fatalf("Authors = %#v", work.Authors)
	}
	if work.Authors[0].Name != "Ada Lovelace" || work.Authors[1].Name != "Grace Hopper" {
		t.Fatalf("author order = %#v", work.Authors)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("ProviderRecords = %#v", work.ProviderRecords)
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderIEEE || rec.OriginalID != "8901234" {
		t.Fatalf("record = %#v", rec)
	}
	if rec.Rights.Access != domain.AccessOfficialAPI {
		t.Fatalf("rights access = %q", rec.Rights.Access)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must not set open_license without a license")
	}
	if !strings.Contains(strings.ToLower(rec.Rights.Evidence), "open access") {
		t.Fatalf("evidence = %q", rec.Rights.Evidence)
	}
	for _, field := range []string{"doi", "title", "authors", "abstract", "year", "citation_count"} {
		src, ok := work.Provenance[field]
		if !ok || len(src) != 1 || src[0].Provider != domain.ProviderIEEE {
			t.Fatalf("provenance[%s] = %#v", field, work.Provenance[field])
		}
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.URL == "" || cand.MIMEType != "application/pdf" {
		t.Fatalf("candidate = %#v", cand)
	}
	if cand.Auth != domain.AuthNone || cand.Confidence != 0.9 {
		t.Fatalf("candidate auth/conf = %#v", cand)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidate access = %q", cand.Rights.Access)
	}
	if cand.Version != domain.VersionPublished {
		t.Fatalf("version = %q", cand.Version)
	}
	assertNoAPIKey(t, work)
}

func TestSearchMapsNonOAIEEEIDLanding(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"total_records": 1,
		"articles": []any{
			map[string]any{
				"article_number": "55",
				"title":          "Closed Paper",
				"access_type":    "LOCKED",
				"html_url":       "https://ieeexplore.ieee.org/document/55",
				"pdf_url":        "https://ieeexplore.ieee.org/stampPDF/getPDF.jsp?tp=&arnumber=55",
				"authors": map[string]any{
					"authors": []any{
						map[string]any{"full_name": "A One"},
						map[string]any{"full_name": "B Two"},
					},
				},
			},
		},
	}
	body, _ := json.Marshal(payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	work := page.Works[0]
	if work.DOI != "" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "ieee:55" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.ExternalIDs[domain.ProviderIEEE] != "55" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
	// Preserve response order when author_order not positive.
	if len(work.Authors) != 2 || work.Authors[0].Name != "A One" || work.Authors[1].Name != "B Two" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if work.ProviderRecords[0].Rights.Access != domain.AccessUnknown {
		t.Fatalf("rights = %#v", work.ProviderRecords[0].Rights)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("candidates = %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.URL != "" {
		t.Fatalf("non-OA must not expose pdf URL as downloadable, got %q", cand.URL)
	}
	if cand.LandingPageURL != "https://ieeexplore.ieee.org/document/55" {
		t.Fatalf("landing = %q", cand.LandingPageURL)
	}
	if cand.Rights.Access != domain.AccessLandingPage || cand.Auth != domain.AuthNone || cand.Confidence != 0.6 {
		t.Fatalf("candidate = %#v", cand)
	}
	assertNoAPIKey(t, work)
}

func TestGetByArticleIDObjectAndArticlesWrapper(t *testing.T) {
	t.Parallel()

	t.Run("object", func(t *testing.T) {
		var got *http.Request
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{
				"article_number":"77",
				"title":"Detail Object",
				"doi":"10.1109/TEST.2021.1",
				"publication_year":"2021",
				"html_url":"https://ieeexplore.ieee.org/document/77",
				"access_type":"IEEE"
			}`)
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "ua", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		work, err := client.GetByArticleID(context.Background(), "77")
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatal("request missing")
		}
		if got.URL.Path != "/api/v1/search/document/77" {
			t.Fatalf("path = %q", got.URL.Path)
		}
		if got.URL.Query().Get("apikey") != testAPIKey {
			t.Fatal("apikey missing on detail")
		}
		if work.Title != "Detail Object" || work.DOI != "10.1109/test.2021.1" || work.Year != 2021 {
			t.Fatalf("work = %+v", work)
		}
		assertNoAPIKey(t, work)
	})

	t.Run("articles wrapper", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"articles":[{"article_number":"88","title":"Wrapped","doi":"10.1109/W.1"}]}`)
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		work, err := client.GetByArticleID(context.Background(), "88")
		if err != nil {
			t.Fatal(err)
		}
		if work.Title != "Wrapped" || work.ExternalIDs[domain.ProviderIEEE] != "88" {
			t.Fatalf("work = %+v", work)
		}
	})
}

func TestGetByArticleIDInvalidAndNotFound(t *testing.T) {
	t.Parallel()

	client, err := New("https://ieeexploreapi.ieee.org", nil, "", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "  ", "abc", "12a", "1.2", "-3"} {
		_, err := client.GetByArticleID(context.Background(), id)
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("id %q code = %q err=%v", id, apperr.CodeOf(err), err)
		}
		if strings.Contains(err.Error(), testAPIKey) {
			t.Fatalf("api key leaked: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer server.Close()
	c2, err := New(server.URL, server.Client(), "", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c2.GetByArticleID(context.Background(), "999")
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Fatalf("api key leaked: %v", err)
	}
}

func TestStatusErrorMapping(t *testing.T) {
	t.Parallel()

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
				http.Error(w, "nope key="+testAPIKey, tc.status)
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client(), "", testAPIKey)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code = %q want %q err=%v", apperr.CodeOf(err), tc.code, err)
			}
			if strings.Contains(err.Error(), testAPIKey) {
				t.Fatalf("api key leaked in error: %v", err)
			}
		})
	}
}

func TestMalformedTrailingJSONAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("malformed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_records":`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", testAPIKey)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if err == nil || apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), testAPIKey) {
			t.Fatalf("api key leaked: %v", err)
		}
	})

	t.Run("trailing", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_records":0,"articles":[]}{"extra":true}`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", testAPIKey)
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
		if strings.Contains(err.Error(), testAPIKey) {
			t.Fatalf("api key leaked: %v", err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", testAPIKey)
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
		if strings.Contains(err.Error(), testAPIKey) {
			t.Fatalf("api key leaked on cancel: %v", err)
		}
	})
}

func TestClampMaxRecordsAndHelpers(t *testing.T) {
	t.Parallel()
	if clampMaxRecords(0) != 25 || clampMaxRecords(-1) != 25 {
		t.Fatal("default")
	}
	if clampMaxRecords(10) != 10 {
		t.Fatal("pass")
	}
	if clampMaxRecords(201) != 200 {
		t.Fatal("upper")
	}
	if !isOpenAccess("IEEE Open Access") || !isOpenAccess("OA") {
		t.Fatal("oa detection")
	}
	if isOpenAccess("LOCKED") || isOpenAccess("") {
		t.Fatal("non-oa")
	}
	work := mapWork(ieeeArticle{
		ArticleNumber: "1",
		Title:         "T",
		AccessType:    "Open Access",
		PDFURL:        "https://example.com/a.pdf",
		HTMLURL:       "https://example.com/a",
	}, time.Now().UTC())
	if work.FullTextCandidates[0].Rights.Access == domain.AccessOpenLicense {
		t.Fatal("open access must not imply open_license")
	}
}

func assertNoAPIKey(t *testing.T, work domain.Work) {
	t.Helper()
	raw, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testAPIKey) || strings.Contains(string(raw), "apikey=") {
		t.Fatalf("work leaked api key: %s", raw)
	}
	if strings.Contains(work.ID, testAPIKey) {
		t.Fatal("id leaked key")
	}
	for _, rec := range work.ProviderRecords {
		if strings.Contains(rec.SourceURL, testAPIKey) || strings.Contains(rec.OriginalID, testAPIKey) {
			t.Fatalf("record leaked key: %#v", rec)
		}
	}
	for _, c := range work.FullTextCandidates {
		if strings.Contains(c.URL, testAPIKey) || strings.Contains(c.LandingPageURL, testAPIKey) {
			t.Fatalf("candidate leaked key: %#v", c)
		}
	}
}
