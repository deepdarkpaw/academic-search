package springer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestOAMetadataDistinguishesArticleAndPDF(t *testing.T) {
	record := springerRecord{OpenAccess: true}
	for _, format := range []string{"html", "pdf"} {
		record.URL = append(record.URL, struct {
			Format string `json:"format"`
			Value  string `json:"value"`
		}{format, "https://example.org/article." + format})
	}
	cs := mapWork(record, time.Now()).FullTextCandidates
	if len(cs) != 2 || cs[0].LandingPageURL == "" || cs[0].URL != "" || cs[1].Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("candidates=%+v", cs)
	}
}

func TestSearchBasicPlanClampsPageSize(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"result":[{"total":"1","start":"1","pageLength":"25","recordsDisplayed":"1"}],"records":[{"title":"S","publicationName":"Nature Materials","issn":"1476-1122","doi":"10.1007/s1","url":[{"format":"pdf","value":"https://static-content.springer.com/pdf/10.1007/s1.pdf"}]}]}`)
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
	if work := page.Works[0]; work.VenueName != "Nature Materials" || len(work.VenueISSNs) == 0 || work.VenueISSNs[0] != "1476-1122" {
		t.Fatalf("journal=%q ISSNs=%v", work.VenueName, work.VenueISSNs)
	}
	if page.Works[0].FullTextCandidates[0].Rights.Access != domain.AccessUnknown {
		t.Fatal("PDF format alone should not imply public access")
	}
}
