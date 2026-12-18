package sciencedirect

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestSearchUsesAllowedCountAndHeaders(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"search-results":{"opensearch:totalResults":"1","entry":[{"dc:title":"E","prism:publicationName":"Carbon","prism:issn":"00086223","prism:doi":"10.1016/j.x.1","openaccess":true,"link":[{"@ref":"self","@href":"https://api.elsevier.com/content/article/doi/10.1016/j.x.1"}]}]}}`)
	}))
	defer srv.Close()
	client, err := New(srv.URL, srv.Client(), "ua", "els-key", "inst")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "fiber", Limit: 80})
	if err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("X-ELS-APIKey") != "els-key" || got.Header.Get("X-ELS-Insttoken") != "inst" {
		t.Fatalf("headers=%v", got.Header)
	}
	if got.URL.Query().Get("count") != "50" && got.URL.Query().Get("count") != "100" && got.URL.Query().Get("count") != "25" {
		t.Fatalf("count=%s", got.URL.Query().Get("count"))
	}
	if len(page.Works) != 1 || len(page.Works[0].FullTextCandidates) != 1 {
		t.Fatalf("works=%#v", page.Works)
	}
	if work := page.Works[0]; work.VenueName != "Carbon" || len(work.VenueISSNs) == 0 || work.VenueISSNs[0] != "00086223" {
		t.Fatalf("journal=%q ISSNs=%v", work.VenueName, work.VenueISSNs)
	}
	c := page.Works[0].FullTextCandidates[0]
	if c.Auth != domain.AuthAPIKey || c.Rights.Access != domain.AccessOfficialAPI {
		t.Fatalf("OA flag is not an open license or an anonymous endpoint: %+v", c)
	}
}

func TestSearchWorksWithAPIKeyWithoutInstitutionToken(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"search-results":{"opensearch:totalResults":"0","entry":[]}}`)
	}))
	defer srv.Close()
	client, err := New(srv.URL, srv.Client(), "ua", "els-key", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(context.Background(), provider.SearchRequest{Query: "laser", Limit: 25}); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("X-ELS-APIKey") != "els-key" {
		t.Fatalf("api key header=%q", got.Header.Get("X-ELS-APIKey"))
	}
	if got.Header.Get("X-ELS-Insttoken") != "" {
		t.Fatal("unexpected institution token header")
	}
}

func TestSearchRejectsWindowOverflow(t *testing.T) {
	client, err := New("https://api.elsevier.com", nil, "ua", "k", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Search(context.Background(), provider.SearchRequest{Query: "q", Cursor: "6000"})
	if apperr.CodeOf(err) != apperr.CodeCapped {
		t.Fatalf("err=%v", err)
	}
}
