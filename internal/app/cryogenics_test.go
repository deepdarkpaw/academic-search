package app

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/storage"
)

func TestCryogenicsGroupAndSourceRouting(t *testing.T) {
	var list []provider.Searcher
	fakes := map[domain.Provider]*fakeSearcher{}
	for _, name := range []domain.Provider{domain.ProviderCrossref, domain.ProviderOpenAlex, domain.ProviderDOAJ, domain.ProviderJStage, domain.ProviderArXiv, domain.ProviderSpringer, domain.ProviderIEEE, domain.ProviderScienceDirect, domain.ProviderOptica} {
		fakes[name] = &fakeSearcher{name: name}
		list = append(list, fakes[name])
	}
	s, err := New(Options{Venues: opticalRegistry(t), Searchers: list, Downloader: &fakeDownloader{}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Search(t.Context(), SearchInput{Venues: []string{"group:cryogenics", "JLTP", "Cryogenics", "低温工程", "TEION KOGAKU"}, Query: "cryocooler"})
	if err != nil || len(out.CoverageNotes) != 4 {
		t.Fatalf("coverage: %+v err=%v", out, err)
	}
	for p, expected := range map[domain.Provider]int{domain.ProviderCrossref: 1, domain.ProviderOpenAlex: 1, domain.ProviderDOAJ: 1, domain.ProviderJStage: 2, domain.ProviderArXiv: 0, domain.ProviderSpringer: 2, domain.ProviderIEEE: 2, domain.ProviderScienceDirect: 4, domain.ProviderOptica: 0} {
		if n := int(fakes[p].calls.Load()); n != expected {
			t.Errorf("%s: got %d calls, want %d", p, n, expected)
		}
	}
	if scopes := requestScopes(fakes[domain.ProviderJStage].requests()); !slices.Equal(scopes, []string{"0389-2441", "1344-4905"}) {
		t.Fatalf("jstage scopes=%v", scopes)
	}
	if scopes := fakes[domain.ProviderCrossref].requests()[0].VenueISSNs; len(scopes) != 21 {
		t.Fatalf("ISSNs=%v", scopes)
	}
	for _, v := range []string{"group:missing", "0146-9593", "not-a-real-venue"} {
		if _, err := s.Search(t.Context(), SearchInput{Venues: []string{v}}); apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Errorf("invalid venue %s: %v", v, err)
		}
	}
}

func TestSupplementalIndexesAndUnknownValidISSN(t *testing.T) {
	cr := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, in provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{DOI: "10.1000/x", Title: "X", VenueISSNs: in.VenueISSNs}}}, nil
	}}
	doaj := &fakeSearcher{name: domain.ProviderDOAJ}
	jp := &fakeSearcher{name: domain.ProviderJStage}
	s, err := New(Options{Venues: opticalRegistry(t), Searchers: []provider.Searcher{cr, doaj, jp}, Downloader: &fakeDownloader{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []SearchInput{{Query: "laser"}, {Venues: []string{"OE"}}, {Venues: []string{"低温工学"}, OpenAccessOnly: true}} {
		if _, err := s.Search(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	// The Lancet is deliberately outside the built-in journal catalog.
	p, err := s.Search(t.Context(), SearchInput{Venues: []string{"01406736", "0140-6736"}})
	if err != nil || len(p.Works) != 1 || p.Works[0].VenueID != "0140-6736" || len(cr.requests()[3].VenueISSNs) != 1 || jp.calls.Load() != 0 || doaj.calls.Load() != 0 {
		t.Fatalf("unexpected routing: %+v %v", p, err)
	}
	p, err = s.Search(t.Context(), SearchInput{Query: "helium", Sources: []domain.Provider{domain.ProviderDOAJ, domain.ProviderJStage}})
	if err != nil || jp.calls.Load() != 1 || doaj.calls.Load() != 1 {
		t.Fatalf("explicit supplemental sources: %+v %v", p, err)
	}
}

func TestResearchWindowAndOneSidedYears(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "cryo.db"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	index := &fakeSearcher{name: domain.ProviderDOAJ, fn: func(_ context.Context, in provider.SearchRequest) (provider.SearchPage, error) {
		if in.FromYear != 2020 || in.ToYear != 0 || in.Limit != 50 {
			t.Errorf("unexpected request %+v", in)
		}
		return provider.SearchPage{Capped: true, Scanned: 50, Total: 2000, Works: []domain.Work{{ID: "doaj:test", Title: "article"}}}, nil
	}}
	s, err := New(Options{Venues: opticalRegistry(t), Searchers: []provider.Searcher{index}, Research: store, Downloader: &fakeDownloader{}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.StartResearch(t.Context(), ResearchStartInput{Venues: []string{"制冷学报"}, FromYear: 2020, MaxRequests: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Coverage) != 1 || out.Coverage[0].State != jobStateCapped || out.Coverage[0].Total != 2000 || len(out.CoverageNotes) != 1 || out.CanContinue {
		t.Fatalf("coverage=%+v", out)
	}
	page, err := s.Search(t.Context(), SearchInput{Venues: []string{"制冷学报"}, FromYear: 2020, Limit: 50})
	if err != nil || len(page.Works) != 1 || len(page.Failures) != 1 || page.Failures[0].Code != apperr.CodeCapped || page.NextCursor != "" {
		t.Fatalf("capped page=%+v %v", page, err)
	}
	if nextOpenResearchJob([]storage.ResearchJob{{State: jobStateRunning}, {State: jobStatePlanned}}) != 1 {
		t.Fatal("later sources starved by a long cursor chain")
	}
}
