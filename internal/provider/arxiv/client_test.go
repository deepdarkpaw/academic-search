package arxiv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestNewRequiresValidBaseURL(t *testing.T) {
	t.Parallel()
	if _, err := New("://bad", nil, "ua"); err == nil {
		t.Fatal("expected invalid base URL error")
	}
	if _, err := New("ftp://export.arxiv.org", nil, "ua"); err == nil {
		t.Fatal("expected non-http scheme error")
	}
	if _, err := New("https://", nil, "ua"); err == nil {
		t.Fatal("expected missing host error")
	}
	client, err := New("https://export.arxiv.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	if client.httpClient != http.DefaultClient {
		t.Fatal("nil http client should use DefaultClient")
	}
	if client.Name() != domain.ProviderArXiv {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestSearchBuildsQueryCursorYearMaxSort(t *testing.T) {
	t.Parallel()

	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(emptyFeed(0)))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}

	page, err := client.Search(context.Background(), provider.SearchRequest{
		Query:          `  quantum "optics" \test  `,
		Authors:        []string{"Ada Lovelace", "  ", "Grace Hopper"},
		VenueISSNs:     []string{"0146-9592"},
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
	if got.URL.Path != "/api/query" {
		t.Fatalf("path = %q", got.URL.Path)
	}
	if got.Header.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", got.Header.Get("User-Agent"))
	}
	if got.Header.Get("Accept") != "application/atom+xml" {
		t.Fatalf("Accept = %q", got.Header.Get("Accept"))
	}
	q := got.URL.Query()
	wantSearch := `all:"quantum" AND all:"optics" AND all:"\\test" AND au:"Ada Lovelace" AND au:"Grace Hopper" AND submittedDate:[201901010000 TO 202112312359]`
	if q.Get("search_query") != wantSearch {
		t.Fatalf("search_query = %q\nwant %q", q.Get("search_query"), wantSearch)
	}
	if q.Get("start") != "0" {
		t.Fatalf("start default = %q", q.Get("start"))
	}
	if q.Get("max_results") != "25" {
		t.Fatalf("max_results default = %q", q.Get("max_results"))
	}
	if q.Get("sortBy") != "relevance" {
		t.Fatalf("sortBy = %q", q.Get("sortBy"))
	}
	if q.Get("sortOrder") != "descending" {
		t.Fatalf("sortOrder = %q", q.Get("sortOrder"))
	}
	// VenueISSNs intentionally not sent.
	if strings.Contains(q.Encode(), "issn") {
		t.Fatalf("unexpected issn in query: %s", q.Encode())
	}
}

func TestQueryUsesOnlyExplicitPhrases(t *testing.T) {
	got := buildSearchQuery(provider.SearchRequest{Query: `integrated "frequency comb" laser`})
	if got != `all:"integrated" AND all:"frequency comb" AND all:"laser"` {
		t.Fatalf("query=%q", got)
	}
}

func TestSearchEmptyTermsUsesAllStarAndOpenYearBound(t *testing.T) {
	t.Parallel()

	var search string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		search = r.URL.Query().Get("search_query")
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(emptyFeed(0)))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{FromYear: 2020}); err != nil {
		t.Fatal(err)
	}
	want := `all:* AND submittedDate:[202001010000 TO 999912312359]`
	if search != want {
		t.Fatalf("search_query = %q want %q", search, want)
	}

	if _, err := client.Search(context.Background(), provider.SearchRequest{ToYear: 2018}); err != nil {
		t.Fatal(err)
	}
	want = `all:* AND submittedDate:[000001010000 TO 201812312359]`
	if search != want {
		t.Fatalf("search_query = %q want %q", search, want)
	}
}

func TestSearchCursorClampAndNextCursor(t *testing.T) {
	t.Parallel()

	t.Run("invalid cursor", func(t *testing.T) {
		client, err := New("https://export.arxiv.org", nil, "ua")
		if err != nil {
			t.Fatal(err)
		}
		for _, cur := range []string{"-1", "1.5", "abc", "1e2", " 2", "2 ", "+3"} {
			_, err := client.Search(context.Background(), provider.SearchRequest{Cursor: cur})
			if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
				t.Fatalf("cursor %q code = %q err=%v", cur, apperr.CodeOf(err), err)
			}
		}
	})

	t.Run("clamp max and next cursor", func(t *testing.T) {
		var start, max string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start = r.URL.Query().Get("start")
			max = r.URL.Query().Get("max_results")
			w.Header().Set("Content-Type", "application/atom+xml")
			// total 60, start 25, return 25 entries => next 50
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
			b.WriteString(`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/" xmlns:arxiv="http://arxiv.org/schemas/atom">`)
			b.WriteString(`<opensearch:totalResults>60</opensearch:totalResults>`)
			for i := 0; i < 25; i++ {
				b.WriteString(sampleEntry("http://arxiv.org/abs/2301.0000"+itoa2(i), "T", "", "", nil, nil))
			}
			b.WriteString(`</feed>`)
			_, _ = w.Write([]byte(b.String()))
		}))
		defer server.Close()

		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(context.Background(), provider.SearchRequest{
			Limit:  500,
			Cursor: "25",
		})
		if err != nil {
			t.Fatal(err)
		}
		if start != "25" {
			t.Fatalf("start = %q", start)
		}
		if max != "100" {
			t.Fatalf("max_results clamp = %q", max)
		}
		if page.NextCursor != "50" {
			t.Fatalf("NextCursor = %q", page.NextCursor)
		}
		if len(page.Works) != 25 {
			t.Fatalf("works = %d", len(page.Works))
		}
	})

	t.Run("no next when exhausted", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/atom+xml")
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
			b.WriteString(`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">`)
			b.WriteString(`<opensearch:totalResults>2</opensearch:totalResults>`)
			b.WriteString(sampleEntry("http://arxiv.org/abs/2301.00001", "A", "", "", nil, nil))
			b.WriteString(sampleEntry("http://arxiv.org/abs/2301.00002", "B", "", "", nil, nil))
			b.WriteString(`</feed>`)
			_, _ = w.Write([]byte(b.String()))
		}))
		defer server.Close()

		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(context.Background(), provider.SearchRequest{Cursor: "0", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if page.NextCursor != "" {
			t.Fatalf("NextCursor = %q", page.NextCursor)
		}
	})

	t.Run("no next when empty entries", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(emptyFeed(100)))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		page, err := client.Search(context.Background(), provider.SearchRequest{Cursor: "0"})
		if err != nil {
			t.Fatal(err)
		}
		if page.NextCursor != "" {
			t.Fatalf("NextCursor = %q", page.NextCursor)
		}
	})
}

func TestSearchCancellation(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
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
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled in chain, got %v", err)
	}
}

func TestSearchMapsWorkProvenancePDFRights(t *testing.T) {
	t.Parallel()

	body := `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"
      xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/"
      xmlns:arxiv="http://arxiv.org/schemas/atom">
  <opensearch:totalResults>1</opensearch:totalResults>
  <entry>
    <id>http://arxiv.org/abs/2301.12345v2</id>
    <title>  Quantum   Optics
    Review  </title>
    <summary>
      Line one.
      Line two.
    </summary>
    <published>2023-01-15T12:00:00Z</published>
    <updated>2023-02-01T00:00:00Z</updated>
    <author><name>  Ada   Lovelace </name></author>
    <author><name>Grace Hopper</name></author>
    <link href="http://arxiv.org/abs/2301.12345v2" rel="alternate" type="text/html"/>
    <link title="pdf" href="http://arxiv.org/pdf/2301.12345v2" rel="related" type="application/pdf"/>
    <arxiv:doi>10.1000/ABC.1</arxiv:doi>
    <arxiv:journal_ref>Opt. Lett. 48, 1 (2023)</arxiv:journal_ref>
  </entry>
</feed>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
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
	if work.DOI != "10.1000/abc.1" {
		t.Fatalf("DOI = %q", work.DOI)
	}
	if work.ID != "doi:10.1000/abc.1" {
		t.Fatalf("ID = %q", work.ID)
	}
	if work.Title != "Quantum Optics Review" {
		t.Fatalf("Title = %q", work.Title)
	}
	if work.Abstract != "Line one. Line two." {
		t.Fatalf("Abstract = %q", work.Abstract)
	}
	if work.Year != 2023 {
		t.Fatalf("Year = %d", work.Year)
	}
	if work.ExternalIDs[domain.ProviderArXiv] != "2301.12345v2" {
		t.Fatalf("ExternalIDs = %#v", work.ExternalIDs)
	}
	if len(work.Authors) != 2 || work.Authors[0].Name != "Ada Lovelace" || work.Authors[1].Name != "Grace Hopper" {
		t.Fatalf("Authors = %#v", work.Authors)
	}
	if len(work.ProviderRecords) != 1 {
		t.Fatalf("ProviderRecords = %#v", work.ProviderRecords)
	}
	rec := work.ProviderRecords[0]
	if rec.Provider != domain.ProviderArXiv || rec.OriginalID != "2301.12345v2" {
		t.Fatalf("record = %#v", rec)
	}
	if rec.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("rights access = %q", rec.Rights.Access)
	}
	if rec.Rights.Evidence != "official arXiv record" {
		t.Fatalf("rights evidence = %q", rec.Rights.Evidence)
	}
	if rec.Rights.Access == domain.AccessOpenLicense {
		t.Fatal("must not mark AccessOpenLicense without license data")
	}
	if work.Provenance["doi"] == nil || work.Provenance["title"] == nil || work.Provenance["authors"] == nil ||
		work.Provenance["abstract"] == nil || work.Provenance["year"] == nil {
		t.Fatalf("provenance incomplete: %#v", work.Provenance)
	}
	if len(work.FullTextCandidates) != 1 {
		t.Fatalf("FullTextCandidates = %#v", work.FullTextCandidates)
	}
	cand := work.FullTextCandidates[0]
	if cand.URL != "http://arxiv.org/pdf/2301.12345v2" {
		t.Fatalf("pdf url = %q", cand.URL)
	}
	if cand.LandingPageURL != "http://arxiv.org/abs/2301.12345v2" {
		t.Fatalf("landing = %q", cand.LandingPageURL)
	}
	if cand.Version != domain.VersionPreprint {
		t.Fatalf("version = %q", cand.Version)
	}
	if cand.Auth != domain.AuthNone || cand.Confidence != 0.95 || cand.MIMEType != "application/pdf" {
		t.Fatalf("cand = %#v", cand)
	}
	if cand.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("cand rights = %#v", cand.Rights)
	}
	if rec.RetrievedAt.IsZero() || time.Since(rec.RetrievedAt) > time.Minute {
		t.Fatalf("RetrievedAt = %v", rec.RetrievedAt)
	}
}

func TestSearchNoPDFLink(t *testing.T) {
	t.Parallel()

	body := `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">
  <opensearch:totalResults>1</opensearch:totalResults>
  <entry>
    <id>http://arxiv.org/abs/2301.00001</id>
    <title>No PDF</title>
    <summary>abs</summary>
    <published>2023-01-01T00:00:00Z</published>
    <author><name>A Author</name></author>
    <link href="http://arxiv.org/abs/2301.00001" rel="alternate" type="text/html"/>
  </entry>
</feed>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	work := page.Works[0]
	if work.ID != "arxiv:2301.00001" {
		t.Fatalf("ID = %q", work.ID)
	}
	if len(work.FullTextCandidates) != 0 {
		t.Fatalf("expected no PDF candidates, got %#v", work.FullTextCandidates)
	}
}

func TestGetByArXivIDModernLegacyAndURL(t *testing.T) {
	t.Parallel()

	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("search_query")
		if r.URL.Query().Get("start") != "0" || r.URL.Query().Get("max_results") != "1" {
			t.Errorf("start/max = %q/%q", r.URL.Query().Get("start"), r.URL.Query().Get("max_results"))
		}
		w.Header().Set("Content-Type", "application/atom+xml")
		id := strings.TrimPrefix(gotQuery, "id:")
		_, _ = w.Write([]byte(singleIDFeed(id)))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		in   string
		want string
	}{
		{"2301.12345", "2301.12345"},
		{"2301.12345v2", "2301.12345v2"},
		{"arXiv:2301.12345v1", "2301.12345v1"},
		{"https://arxiv.org/abs/2301.12345", "2301.12345"},
		{"https://arxiv.org/abs/2301.12345v3", "2301.12345v3"},
		{"https://arxiv.org/pdf/2301.12345.pdf", "2301.12345"},
		{"hep-th/9901001", "hep-th/9901001"},
		{"arXiv:math.GT/0309136", "math.gt/0309136"},
		{"https://arxiv.org/abs/hep-th/9901001v1", "hep-th/9901001v1"},
	}
	for _, tc := range cases {
		work, err := client.GetByArXivID(context.Background(), tc.in)
		if err != nil {
			t.Fatalf("input %q: %v", tc.in, err)
		}
		if gotQuery != "id:"+tc.want {
			t.Fatalf("input %q search_query = %q want id:%s", tc.in, gotQuery, tc.want)
		}
		if work.ExternalIDs[domain.ProviderArXiv] != tc.want {
			t.Fatalf("input %q ExternalIDs = %#v", tc.in, work.ExternalIDs)
		}
	}
}

func TestGetByArXivIDInvalidAndNotFound(t *testing.T) {
	t.Parallel()

	client, err := New("https://export.arxiv.org", nil, "ua")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "not-an-id", "123.45", "arxiv:", "foo/bar"} {
		_, err := client.GetByArXivID(context.Background(), id)
		if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Fatalf("id %q code = %q err=%v", id, apperr.CodeOf(err), err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write([]byte(emptyFeed(0)))
	}))
	defer server.Close()
	client, err = New(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetByArXivID(context.Background(), "2301.12345")
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
	}
}

func TestStatusMapping(t *testing.T) {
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
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "nope", tc.status)
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client(), "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code = %q want %q err=%v", apperr.CodeOf(err), tc.code, err)
			}
		})
	}
}

func TestMalformedAndOversizedXML(t *testing.T) {
	t.Parallel()

	t.Run("malformed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(`<feed><entry></feed>`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
		}
	})

	t.Run("trailing content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(emptyFeed(0) + `<extra/>`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
		}
		if !strings.Contains(err.Error(), "trailing") {
			t.Fatalf("expected trailing error, got %v", err)
		}
	})

	t.Run("oversized", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/atom+xml")
			// Stream more than 16MB without allocating a giant string on the test side.
			_, _ = w.Write([]byte(`<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">`))
			chunk := strings.Repeat("a", 1024*1024)
			for i := 0; i < 17; i++ {
				if _, err := io.WriteString(w, "<title>"+chunk+"</title>"); err != nil {
					return
				}
			}
			_, _ = w.Write([]byte(`</feed>`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(context.Background(), provider.SearchRequest{Query: "x"})
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q err=%v", apperr.CodeOf(err), err)
		}
		if !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected exceeds error, got %v", err)
		}
	})
}

func emptyFeed(total int) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">` +
		`<opensearch:totalResults>` + itoa(total) + `</opensearch:totalResults>` +
		`</feed>`
}

func singleIDFeed(id string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/" xmlns:arxiv="http://arxiv.org/schemas/atom">` +
		`<opensearch:totalResults>1</opensearch:totalResults>` +
		sampleEntry("http://arxiv.org/abs/"+id, "Title", "Summary", "2020-01-01T00:00:00Z",
			[]string{"Author"},
			[]string{`title="pdf" href="http://arxiv.org/pdf/` + id + `" rel="related" type="application/pdf"`}) +
		`</feed>`
}

func sampleEntry(id, title, summary, published string, authors []string, links []string) string {
	var b strings.Builder
	b.WriteString(`<entry>`)
	b.WriteString(`<id>` + id + `</id>`)
	b.WriteString(`<title>` + title + `</title>`)
	if summary != "" {
		b.WriteString(`<summary>` + summary + `</summary>`)
	}
	if published != "" {
		b.WriteString(`<published>` + published + `</published>`)
	}
	for _, a := range authors {
		b.WriteString(`<author><name>` + a + `</name></author>`)
	}
	for _, l := range links {
		b.WriteString(`<link ` + l + `/>`)
	}
	b.WriteString(`</entry>`)
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

func itoa2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}
