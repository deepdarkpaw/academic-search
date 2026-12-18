package doaj

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

const testArticle = `{"id":"00c69ab714c74c09abca063fbedf3a3f","bibjson":{
 "identifier":[{"type":"pissn","id":"0253-4339"}],"year":"2026","title":"Stirling/Pulse Tube Hybrid Cryocooler",
 "abstract":"Measured cooling powers.","author":[{"name":"Dai Wei"}],"journal":{"title":"Journal of Refrigeration"},
 "link":[{"type":"fulltext","url":"https://www.zhilengxuebao.com/zh/article/doi/10.12465/issn.0253-4339.20251119001/"},
 {"type":"fulltext","url":"javascript:bad"},{"type":"other","url":"https://example.com/"}]}}`

func TestSearchAndGetByID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v4/articles/") {
			if r.URL.Path != "/api/v4/articles/00c69ab714c74c09abca063fbedf3a3f" {
				t.Errorf("path=%s", r.URL.Path)
			}
			_, _ = io.WriteString(w, testArticle)
			return
		}
		for _, term := range []string{`/api/v4/search/articles/`, `title:"pulse tube"`, `abstract:"cryocooler"`, `bibjson.author.name:"Dai Wei"`, `(issn:"0253-4339" OR issn:"2097-650X")`, `bibjson.year:[2020 TO 9999]`} {
			if !strings.Contains(r.URL.Path, term) {
				t.Errorf("missing %s in %s", term, r.URL.Path)
			}
		}
		if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("pageSize") != "1" {
			t.Errorf("query=%v", r.URL.Query())
		}
		_, _ = fmt.Fprintf(w, `{"total":3,"results":[%s]}`, testArticle)
	}))
	defer srv.Close()
	client, err := New(srv.URL, srv.Client(), "test")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(t.Context(), provider.SearchRequest{Query: `"pulse tube" cryocooler`, Authors: []string{"Dai Wei"}, VenueISSNs: []string{"02534339", "2097-650X"}, FromYear: 2020, Limit: 1, Cursor: "2", OpenAccessOnly: true})
	if err != nil || len(page.Works) != 1 || page.Total != 3 || page.NextCursor != "3" {
		t.Fatalf("%+v: %v", page, err)
	}
	work := page.Works[0]
	if work.ID != "doaj:00c69ab714c74c09abca063fbedf3a3f" || work.DOI != "" || len(work.Authors) != 1 || work.Year != 2026 || len(work.VenueISSNs) != 1 || len(work.FullTextCandidates) != 1 {
		t.Fatalf("%+v", work)
	}
	if work.VenueName != "Journal of Refrigeration" {
		t.Fatalf("journal = %q", work.VenueName)
	}
	cand := work.FullTextCandidates[0]
	if cand.Rights.Access != domain.AccessFreeToRead || cand.ResolvedArtifactKind() != domain.ArtifactLanding || cand.URL != "" {
		t.Fatalf("landing=%+v", cand)
	}
	detail, err := client.GetByID(t.Context(), work.ExternalIDs[domain.ProviderDOAJ])
	if err != nil || detail.ID != work.ID {
		t.Fatalf("%+v: %v", detail, err)
	}
	if _, err := client.GetByID(t.Context(), "../article"); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("bad id: %v", err)
	}
}

func TestWindowAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "limited") {
			http.Error(w, "upstream", 429)
			return
		}
		if r.URL.Query().Get("pageSize") != "50" {
			t.Errorf("size=%v", r.URL.Query())
		}
		_, _ = fmt.Fprintf(w, `{"total":1200,"results":[%s]}`, strings.Repeat(testArticle+",", 49)+testArticle)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, srv.Client(), "")
	page, err := c.Search(t.Context(), provider.SearchRequest{Query: "cryogenic", Limit: 100, Cursor: "20"})
	if err != nil || !page.Capped || page.NextCursor != "" || len(page.Works) != 50 {
		t.Fatalf("cap=%v n=%d err=%v", page.Capped, len(page.Works), err)
	}
	for cursor, want := range map[string]apperr.Code{"-1": apperr.CodeInvalidCursor, "21": apperr.CodeCapped, "": apperr.CodeRateLimited} {
		if _, err := c.Search(t.Context(), provider.SearchRequest{Query: "limited", Limit: 50, Cursor: cursor}); apperr.CodeOf(err) != want {
			t.Errorf("cursor=%s err=%v", cursor, err)
		}
	}
}
