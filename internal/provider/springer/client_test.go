package springer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestSearchBasicPlanClampsPageSize(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"result":[{"total":"1","start":"1","pageLength":"25","recordsDisplayed":"1"}],"records":[{"title":"S","doi":"10.1007/s1","url":[{"format":"pdf","value":"https://static-content.springer.com/pdf/10.1007/s1.pdf"}]}]}`)
	}))
	defer srv.Close()
	client, err := New(srv.URL, srv.Client(), "ua", "k", "basic")
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Search(context.Background(), provider.SearchRequest{Query: "optics", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Query().Get("p") != "25" {
		t.Fatalf("page size=%s", got.URL.Query().Get("p"))
	}
	if len(page.Works) != 1 || page.Works[0].FullTextCandidates[0].ArtifactKind != domain.ArtifactPDF {
		t.Fatalf("works=%#v", page.Works)
	}
}
