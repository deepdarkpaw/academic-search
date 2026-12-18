package app

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/storage"
	"academic-search/internal/venue"
)

func opticalRegistry(t *testing.T) *venue.Registry {
	t.Helper()
	reg, err := venue.Load(filepath.Join("..", "..", "configs", "venues.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func requestScopes(reqs []provider.SearchRequest) []string {
	out := make([]string, 0, len(reqs))
	for _, req := range reqs {
		issns := append([]string(nil), req.VenueISSNs...)
		sort.Strings(issns)
		out = append(out, strings.Join(issns, ","))
	}
	sort.Strings(out)
	return out
}

func TestOpticalJournalSearchRouting(t *testing.T) {
	reg := opticalRegistry(t)
	names := []domain.Provider{
		domain.ProviderCrossref, domain.ProviderOpenAlex, domain.ProviderOptica,
		domain.ProviderScienceDirect, domain.ProviderSpringer, domain.ProviderIEEE,
		domain.ProviderCambridge, domain.ProviderHPLPB, domain.ProviderSciEngine, domain.ProviderArXiv,
		domain.ProviderWOS,
	}
	searchers := make([]provider.Searcher, 0, len(names))
	fakes := make(map[domain.Provider]*fakeSearcher)
	for _, name := range names {
		f := &fakeSearcher{name: name}
		fakes[name] = f
		searchers = append(searchers, f)
	}
	svc, err := New(Options{Venues: reg, Searchers: searchers, Downloader: &fakeDownloader{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Search(context.Background(), SearchInput{
		Query: "laser",
		Venues: []string{
			"Optical Engineering", "Optica", "JOSA A", "JOSA B", "COL",
			"OLT", "OLE", "Optics Communications", "光学精密工程", "应用光学",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []domain.Provider{domain.ProviderCrossref, domain.ProviderOpenAlex} {
		reqs := fakes[name].requests()
		if len(reqs) != 1 || len(reqs[0].VenueISSNs) != 17 {
			t.Errorf("%s scopes=%v, want one request with all 17 ISSNs", name, requestScopes(reqs))
		}
	}
	wantOptica := []string{"0740-3224,1520-8540", "0740-3232,1084-7529,1520-8532", "1671-7694", "2334-2536"}
	if got := requestScopes(fakes[domain.ProviderOptica].requests()); !reflect.DeepEqual(got, wantOptica) {
		t.Errorf("Optica scopes=%v, want %v", got, wantOptica)
	}
	wantElsevier := []string{"0030-3992", "0030-4018", "0143-8166", "1873-0302", "1873-0310", "1879-2545"}
	if got := requestScopes(fakes[domain.ProviderScienceDirect].requests()); !reflect.DeepEqual(got, wantElsevier) {
		t.Errorf("ScienceDirect scopes=%v, want %v", got, wantElsevier)
	}
	wosReqs := fakes[domain.ProviderWOS].requests()
	if len(wosReqs) != 17 {
		t.Fatalf("Web of Science scopes=%d, want all 17 ISSNs across publishers", len(wosReqs))
	}
	for _, req := range wosReqs {
		if len(req.VenueISSNs) != 1 {
			t.Fatalf("Web of Science received a combined ISSN query: %+v", req)
		}
	}
	for _, name := range names[4 : len(names)-1] {
		if calls := fakes[name].calls.Load(); calls != 0 {
			t.Errorf("unrelated source %s received %d requests", name, calls)
		}
	}
}

func TestIndividualJournalsShareQuickAndDurableScopes(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "journals.db"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cr := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{
			DOI: "10.1000/example", Title: "Example", VenueISSNs: []string{"1079-7114"},
		}}}, nil
	}}
	ieee := &fakeSearcher{name: domain.ProviderIEEE}
	op := &fakeSearcher{name: domain.ProviderOptica}
	svc, err := New(Options{Venues: opticalRegistry(t), Searchers: []provider.Searcher{cr, ieee, op}, Research: store, Downloader: &fakeDownloader{}})
	if err != nil {
		t.Fatal(err)
	}
	// Resolve each chosen journal only once, regardless of how it was named.
	journals := []string{"JLT", "JACS", "prl", "00319007", "IEEE TAP", "Adv. Mater.", "化工学报", "Physical Review Letters"}
	page, err := svc.Search(t.Context(), SearchInput{Venues: journals, FromYear: 2024})
	if err != nil || len(page.Works) != 1 || page.Works[0].VenueID != "physical-review-letters" {
		t.Fatalf("quick search: %+v err=%v", page, err)
	}
	if got := requestScopes(ieee.requests()); !reflect.DeepEqual(got, []string{"0018-926X", "0733-8724", "1558-2213", "1558-2221"}) {
		t.Fatalf("IEEE scopes: %v", got)
	}
	if got := requestScopes(op.requests()); !reflect.DeepEqual(got, []string{"0733-8724,1558-2213"}) {
		t.Fatalf("Optica scopes: %v", got)
	}
	want := "0002-7863,0018-926X,0031-9007,0438-1157,0733-8724,0935-9648,1079-7114,1520-5126,1521-4095,1558-2213,1558-2221"
	run, err := svc.StartResearch(t.Context(), ResearchStartInput{Venues: journals, Sources: []domain.Provider{domain.ProviderCrossref}, FromYear: 2024})
	if err != nil || len(run.Coverage) != 1 || run.UniqueWorks != 1 {
		t.Fatalf("durable scope: %+v err=%v", run, err)
	}
	if got := requestScopes(cr.requests()); !reflect.DeepEqual(got, []string{want, want}) {
		t.Fatalf("journal ISSNs: %v", got)
	}
}

func TestProviderJournalMetadataResolution(t *testing.T) {
	svc := &Service{venues: opticalRegistry(t)}
	for _, tc := range []struct {
		work domain.Work
		want string
	}{
		{domain.Work{VenueName: "Nature Photonics"}, "nature-photonics"},
		{domain.Work{VenueName: "Nature", VenueISSNs: []string{"", "17494893"}}, "nature-photonics"},
		{domain.Work{VenueName: "Nature", VenueISSNs: []string{"01406736"}}, "0140-6736"},
		{domain.Work{VenueName: "Physical Review"}, ""},
	} {
		work := tc.work
		svc.resolveWorkVenue(&work)
		if work.VenueID != tc.want || work.VenueName != "" || work.VenueISSNs != nil {
			t.Errorf("resolved metadata: got %+v, want %q", work, tc.want)
		}
	}
}

func TestSingleISSNPublisherScopes(t *testing.T) {
	venues := []resolvedVenue{
		{Venue: domain.Venue{ID: "springer-a", Platforms: []string{"springer"}}, ISSNs: []string{"0946-2171", "1432-0649"}},
		{Venue: domain.Venue{ID: "springer-b", Platforms: []string{"springer"}}, ISSNs: []string{"0306-8919"}},
		{Venue: domain.Venue{ID: "elsevier", Platforms: []string{"sciencedirect"}}, ISSNs: []string{"0030-3992"}},
	}
	scopes := venueSearchScopes(domain.ProviderSpringer, venues)
	if len(scopes) != 3 {
		t.Fatalf("Springer scopes=%v", scopes)
	}
	seen := make(map[string]bool)
	for _, scope := range scopes {
		if len(scope.issns) != 1 || seen[scope.key] {
			t.Fatalf("invalid independent scope: %+v", scope)
		}
		seen[scope.key] = true
	}
}

func TestOpticalResearchScopesPersistAcrossRestart(t *testing.T) {
	reg := opticalRegistry(t)
	ctx := context.Background()
	paged := func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		scope := strings.Join(req.VenueISSNs, "_")
		page := provider.SearchPage{Works: []domain.Work{{DOI: "10.1000/" + scope + req.Cursor, Title: scope}}}
		if req.Cursor == "" {
			page.NextCursor = "next"
		} else if req.Cursor != "next" {
			t.Errorf("unexpected scope cursor %q", req.Cursor)
		}
		return page, nil
	}
	cr := &fakeSearcher{name: domain.ProviderCrossref, fn: paged}
	op := &fakeSearcher{name: domain.ProviderOptica, fn: paged}
	sd := &fakeSearcher{name: domain.ProviderScienceDirect, fn: paged}
	ar := &fakeSearcher{name: domain.ProviderArXiv, fn: paged}
	path := filepath.Join(t.TempDir(), "research.db")
	store, err := storage.Open(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Venues: reg, Searchers: []provider.Searcher{cr, op, sd, ar}, Downloader: &fakeDownloader{}, Research: store}
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.StartResearch(ctx, ResearchStartInput{
		Query: "laser", Venues: []string{"JOSA A", "COL", "OLT", "Optical Engineering"}, MaxRequests: 1,
	})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	opts.Research = store
	svc, err = New(opts)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := store.ListResearchJobs(ctx, started.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 5 {
		t.Fatalf("jobs=%d, want Crossref + 2 Optica journals + 2 Elsevier ISSNs", len(jobs))
	}
	for _, job := range jobs {
		if len(job.VenueISSNs) == 0 {
			t.Fatalf("journal scope not persisted: %+v", job)
		}
	}
	out, err := svc.ContinueResearch(ctx, ResearchContinueInput{RunID: started.RunID, MaxRequests: 32})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != researchStateExhausted || ar.calls.Load() != 0 {
		t.Fatalf("state=%s arxiv calls=%d", out.State, ar.calls.Load())
	}
	if cr.calls.Load() != 2 || op.calls.Load() != 4 || sd.calls.Load() != 4 {
		t.Fatalf("calls Crossref=%d Optica=%d ScienceDirect=%d", cr.calls.Load(), op.calls.Load(), sd.calls.Load())
	}
	wantOptica := []string{"0740-3232,1084-7529,1520-8532", "0740-3232,1084-7529,1520-8532", "1671-7694", "1671-7694"}
	if got := requestScopes(op.requests()); !reflect.DeepEqual(got, wantOptica) {
		t.Errorf("Optica resumed scopes=%v, want %v", got, wantOptica)
	}
	wantElsevier := []string{"0030-3992", "0030-3992", "1879-2545", "1879-2545"}
	if got := requestScopes(sd.requests()); !reflect.DeepEqual(got, wantElsevier) {
		t.Errorf("Elsevier resumed scopes=%v, want %v", got, wantElsevier)
	}
}

func TestResearchSupportsJournalOnlySearch(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "journal-only.db"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	optica := &fakeSearcher{name: domain.ProviderOptica}
	svc, err := New(Options{
		Venues: opticalRegistry(t), Searchers: []provider.Searcher{optica},
		Downloader: &fakeDownloader{}, Research: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.StartResearch(context.Background(), ResearchStartInput{
		Venues: []string{"JOSA A", "JOSA B"}, FromYear: 2024, ToYear: 2025,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != researchStateExhausted || optica.calls.Load() != 2 {
		t.Fatalf("state=%s calls=%d", out.State, optica.calls.Load())
	}
	for _, req := range optica.requests() {
		if req.Query != "" || req.FromYear != 2024 || req.ToYear != 2025 || len(req.VenueISSNs) == 0 {
			t.Fatalf("journal-only request=%+v", req)
		}
	}
}
