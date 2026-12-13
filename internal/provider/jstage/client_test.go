package jstage

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

const sampleFeed = `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:prism="http://prismstandard.org/namespaces/basic/2.0/" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">
 <result><status>0</status></result><opensearch:totalResults>4</opensearch:totalResults><opensearch:startIndex>2</opensearch:startIndex>
 <entry><article_title><ja>小型冷凍を用いたヘリウム液化機/再凝縮装置</ja><en><![CDATA[Helium &amp; Cryocoolers]]></en></article_title>
 <article_link><en>https://www.jstage.jst.go.jp/article/jcsj/56/3/56_135/_article</en><ja>https://www.jstage.jst.go.jp/article/jcsj/56/3/56_135/_article/-char/ja/</ja></article_link>
 <author><en><name>YOSHIDA Shigeru</name></en><ja><name>吉田 茂</name></ja></author>
 <prism:issn>0389-2441</prism:issn><prism:eIssn>1880-0408</prism:eIssn><pubyear>2021</pubyear><prism:doi>10.2221/jcsj.56.135</prism:doi></entry>
 <entry><prism:issn>1344-4905</prism:issn><article_title><en>Other journal</en></article_title><prism:doi>10.1000/wrong</prism:doi></entry></feed>`

func TestJStageScopedBilingualSearchAndCursor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/searchapi/do" || q.Get("service") != "3" || q.Get("issn") != "1880-0408" || q.Get("pubyearfrom") != "2020" || q.Get("pubyearto") != "2025" || q.Get("count") != "2" || q.Get("start") != "2" || q.Get("text") == "" || q.Get("author") != "吉田" {
			t.Errorf("request=%s", r.URL)
		}
		_, _ = io.WriteString(w, sampleFeed)
	}))
	defer srv.Close()
	c, err := New(srv.URL, srv.Client(), "test")
	if err != nil {
		t.Fatal(err)
	}
	for q, title := range map[string]string{"冷凍機": "小型冷凍を用いたヘリウム液化機/再凝縮装置", "cryocooler": "Helium & Cryocoolers"} {
		page, err := c.Search(t.Context(), provider.SearchRequest{Query: q, Authors: []string{"吉田"}, VenueISSNs: []string{"18800408"}, FromYear: 2020, ToYear: 2025, Limit: 2, Cursor: "2"})
		if err != nil || len(page.Works) != 1 || page.Scanned != 2 || page.Total != 4 || page.NextCursor != "4" {
			t.Fatalf("%+v %v", page, err)
		}
		work := page.Works[0]
		if work.Title != title || work.DOI != "10.2221/jcsj.56.135" || work.Year != 2021 || len(work.Authors) != 1 || len(work.FullTextCandidates) != 1 || work.FullTextCandidates[0].ResolvedArtifactKind() != domain.ArtifactLanding {
			t.Fatalf("%+v", work)
		}
	}
}

func TestJStageLargeSearchStillPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<feed xmlns="http://www.w3.org/2005/Atom"><result><status>WARN_002</status></result><totalResults>3358</totalResults><startIndex>1001</startIndex><entry><article_title><ja>冷凍機</ja></article_title><doi>10.2221/jcsj.3.262</doi></entry></feed>`)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, srv.Client(), "")
	page, err := c.Search(t.Context(), provider.SearchRequest{Query: "cryocooler", Limit: 1, Cursor: "1001"})
	if err != nil || page.NextCursor != "1002" || page.Capped || len(page.Works) != 1 {
		t.Fatalf("large query=%+v err=%v", page, err)
	}
}

func TestJStageErrorsAreNotEmptySuccesses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `<feed xmlns="http://www.w3.org/2005/Atom"><result><status>%s</status></result><entry/></feed>`, r.URL.Query().Get("text"))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, srv.Client(), "")
	for q, code := range map[string]apperr.Code{"ERR_003": apperr.CodeRateLimited, "ERR_006": apperr.CodeInvalidArgument, "SYS_ERR_009": apperr.CodeProviderUnavailable} {
		if _, err := c.Search(t.Context(), provider.SearchRequest{Query: q}); apperr.CodeOf(err) != code {
			t.Errorf("%s: %v", q, err)
		}
	}
	p, err := c.Search(t.Context(), provider.SearchRequest{Query: "ERR_001"})
	if err != nil || len(p.Works) != 0 || p.NextCursor != "" {
		t.Fatalf("no results: %+v %v", p, err)
	}
	if _, err := c.Search(t.Context(), provider.SearchRequest{Query: "cryocooler", OpenAccessOnly: true}); apperr.CodeOf(err) != apperr.CodeUnsupportedFilter {
		t.Errorf("OA-only: %v", err)
	}
}
