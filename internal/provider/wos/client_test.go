package wos

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestSearchUsesHeaderAndPageLimit(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"metadata":{"total":2,"page":1,"limit":50},"hits":[{"uid":"WOS:1","title":"A","source":{"publishYear":2024,"sourceTitle":"Physical Review Letters"},"identifiers":{"doi":"10.1000/wos","eissn":"1079-7114"}}]}`)
	}))
	defer srv.Close()
	client, err := New(srv.URL, srv.Client(), "ua", "secret-key", "WOS")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "laser", Limit: 80})
	if err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("X-ApiKey") != "secret-key" {
		t.Fatalf("missing header: %v", got.Header)
	}
	if got.URL.Query().Get("limit") != "50" {
		t.Fatalf("limit=%s", got.URL.Query().Get("limit"))
	}
	if got.URL.RawQuery != "" && (got.URL.Query().Get("apikey") != "" || got.URL.Query().Has("X-ApiKey")) {
		t.Fatalf("key leaked into query: %s", got.URL.RawQuery)
	}
	if len(page.Works) != 1 || page.Works[0].ExternalIDs[domain.ProviderWOS] != "WOS:1" {
		t.Fatalf("works=%#v", page.Works)
	}
	if work := page.Works[0]; work.VenueName != "Physical Review Letters" || len(work.VenueISSNs) < 2 || work.VenueISSNs[1] != "1079-7114" {
		t.Fatalf("journal=%q ISSNs=%v", work.VenueName, work.VenueISSNs)
	}
}
