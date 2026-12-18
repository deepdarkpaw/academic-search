package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/storage"
	"academic-search/internal/venue"
)

func testRegistry(t *testing.T) *venue.Registry {
	t.Helper()
	reg, err := venue.New([]domain.Venue{
		{
			ID: "optics-letters", Name: "Optics Letters", ISSNs: []string{"0146-9592", "1539-4794"},
			Publisher: "Optica", Platforms: []string{"optica"}, Target: true,
		},
		{
			ID: "ieee-jqe", Name: "IEEE Journal of Quantum Electronics", ISSNs: []string{"0018-9197"},
			Publisher: "IEEE", Platforms: []string{"ieee-xplore"}, Target: true,
		},
		{
			ID: "hplse", Name: "High Power Laser Science and Engineering", ISSNs: []string{"2095-4719"},
			Publisher: "Cambridge", Platforms: []string{"cambridge-core"}, Target: true,
		},
		{
			ID: "hplpb", Name: "High Power Laser and Particle Beams", ISSNs: []string{"1001-4322"},
			Publisher: "IAPCM", Platforms: []string{"hplpb"}, Target: true,
		},
		{
			ID: "irla", Name: "Infrared and Laser Engineering", ISSNs: []string{"1007-2276"},
			Publisher: "CSA", Platforms: []string{"sciengine"}, Target: true,
		},
	})
	if err != nil {
		t.Fatalf("venue registry: %v", err)
	}
	return reg
}

type fakeSearcher struct {
	name     domain.Provider
	fn       func(context.Context, provider.SearchRequest) (provider.SearchPage, error)
	calls    atomic.Int32
	lastReqs []provider.SearchRequest
	mu       sync.Mutex
}

func (f *fakeSearcher) Name() domain.Provider { return f.name }
func (f *fakeSearcher) Search(ctx context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.lastReqs = append(f.lastReqs, req)
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(ctx, req)
	}
	return provider.SearchPage{}, nil
}
func (f *fakeSearcher) requests() []provider.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]provider.SearchRequest, len(f.lastReqs))
	copy(out, f.lastReqs)
	return out
}

type fakeDetailer struct {
	name domain.Provider
	fn   func(context.Context, string) (domain.Work, error)
}

func (f *fakeDetailer) Name() domain.Provider { return f.name }
func (f *fakeDetailer) GetByDOI(ctx context.Context, doi string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, doi)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

type fakeFinder struct {
	name domain.Provider
	fn   func(context.Context, string) ([]domain.FullTextCandidate, error)
}

func (f *fakeFinder) Name() domain.Provider { return f.name }
func (f *fakeFinder) FindFullText(ctx context.Context, doi string) ([]domain.FullTextCandidate, error) {
	if f.fn != nil {
		return f.fn(ctx, doi)
	}
	return nil, nil
}

type fakeOpenAlex struct {
	fn func(context.Context, string) (domain.Work, error)
}

func (f *fakeOpenAlex) GetByID(ctx context.Context, id string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, id)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

type fakeIEEE struct {
	fn func(context.Context, string) (domain.Work, error)
}

func (f *fakeIEEE) GetByArticleID(ctx context.Context, id string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, id)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

type fakeArXiv struct {
	fn func(context.Context, string) (domain.Work, error)
}

func (f *fakeArXiv) GetByArXivID(ctx context.Context, id string) (domain.Work, error) {
	if f.fn != nil {
		return f.fn(ctx, id)
	}
	return domain.Work{}, apperr.New(apperr.CodeNotFound, "missing")
}

type memCache struct {
	mu    sync.Mutex
	data  map[string][]byte
	puts  int
	gets  int
	failG bool
	failP bool
}

func (m *memCache) GetCache(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	if m.failG {
		return nil, false, errors.New("cache get boom")
	}
	if m.data == nil {
		return nil, false, nil
	}
	v, ok := m.data[key]
	if !ok {
		return nil, false, nil
	}
	out := append([]byte(nil), v...)
	return out, true, nil
}

func (m *memCache) PutCache(_ context.Context, key string, _ domain.Provider, value []byte, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	if m.failP {
		return errors.New("cache put boom")
	}
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[key] = append([]byte(nil), value...)
	return nil
}

type fakeDownloader struct {
	fn       func(context.Context, string, domain.FullTextCandidate, string, access.Credentials) (domain.DownloadRecord, error)
	lastName string
	lastCred access.Credentials
	mu       sync.Mutex
}

func (d *fakeDownloader) Download(ctx context.Context, workID string, c domain.FullTextCandidate, filename string, creds access.Credentials) (domain.DownloadRecord, error) {
	d.mu.Lock()
	d.lastName = filename
	d.lastCred = cloneCredentials(creds)
	d.mu.Unlock()
	if d.fn != nil {
		return d.fn(ctx, workID, c, filename, creds)
	}
	return domain.DownloadRecord{ID: "dl-1", WorkID: workID, Status: domain.DownloadCompleted, CandidateURL: c.URL}, nil
}

func baseOpts(t *testing.T, searchers ...provider.Searcher) Options {
	t.Helper()
	if len(searchers) == 0 {
		searchers = []provider.Searcher{&fakeSearcher{name: domain.ProviderCrossref}}
	}
	return Options{
		Venues:     testRegistry(t),
		Searchers:  searchers,
		Downloader: &fakeDownloader{},
	}
}

func TestNewValidation(t *testing.T) {
	reg := testRegistry(t)
	dl := &fakeDownloader{}
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected error for empty options")
	}
	if _, err := New(Options{Venues: reg, Downloader: dl}); err == nil {
		t.Fatal("expected missing searcher error")
	}
	if _, err := New(Options{Venues: reg, Searchers: []provider.Searcher{&fakeSearcher{name: domain.ProviderCrossref}}}); err == nil {
		t.Fatal("expected missing downloader error")
	}
	svc, err := New(Options{Venues: reg, Searchers: []provider.Searcher{&fakeSearcher{name: domain.ProviderCrossref}}, Downloader: dl})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if svc.cacheTTL != 24*time.Hour {
		t.Fatalf("default cache ttl = %v", svc.cacheTTL)
	}
}

func TestSearchValidation(t *testing.T) {
	svc, err := New(baseOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Search(context.Background(), SearchInput{}); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty input: %v", err)
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", FromYear: 2020, ToYear: 2010}); err == nil {
		t.Fatal("expected year range error")
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Sort: "popular"}); err == nil {
		t.Fatal("expected sort error")
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Venues: []string{"no-such-venue"}}); err == nil {
		t.Fatal("expected unknown venue")
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Sources: []domain.Provider{"nope"}}); err == nil {
		t.Fatal("expected unknown source")
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Sources: []domain.Provider{domain.ProviderUnpaywall}}); err == nil {
		t.Fatal("expected unpaywall rejection")
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Cursor: "%%%not-base64%%%"}); err == nil {
		t.Fatal("expected malformed cursor")
	}
}

func TestSearchRoutingFanoutAndPlatform(t *testing.T) {
	crossref := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "C", DOI: "10.1000/c", Year: 2020}}}, nil
	}}
	openalex := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "O", DOI: "10.1000/o", Year: 2021}}}, nil
	}}
	ieee := &fakeSearcher{name: domain.ProviderIEEE, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "I-" + strings.Join(req.VenueISSNs, ","), DOI: "10.1000/i" + strings.Join(req.VenueISSNs, "")}}}, nil
	}}
	optica := &fakeSearcher{name: domain.ProviderOptica, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "Opt", DOI: "10.1000/opt" + strings.Join(req.VenueISSNs, "")}}}, nil
	}}
	cambridge := &fakeSearcher{name: domain.ProviderCambridge, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "Cam", DOI: "10.1000/cam"}}}, nil
	}}
	hplpb := &fakeSearcher{name: domain.ProviderHPLPB, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "H", DOI: "10.1000/h"}}}, nil
	}}
	sci := &fakeSearcher{name: domain.ProviderSciEngine, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "S", DOI: "10.1000/s"}}}, nil
	}}
	arx := &fakeSearcher{name: domain.ProviderArXiv, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "A", DOI: "10.1000/a"}}}, nil
	}}

	svc, err := New(baseOpts(t, crossref, openalex, ieee, optica, cambridge, hplpb, sci, arx))
	if err != nil {
		t.Fatal(err)
	}

	// Venue filter: IEEE/Optica fanout, platform-only cambridge/hplpb/sci, no arxiv.
	out, err := svc.Search(context.Background(), SearchInput{
		Query:  "laser",
		Venues: []string{"optics-letters", "ieee-jqe", "hplse"},
		Sort:   sortYear,
		Limit:  50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if arx.calls.Load() != 0 {
		t.Fatalf("arxiv should not run with venue filter, calls=%d", arx.calls.Load())
	}
	// IEEE fans out ISSNs; Optica queries each journal once for all ISSN variants.
	if ieee.calls.Load() != 1 {
		t.Fatalf("ieee fanout calls=%d", ieee.calls.Load())
	}
	if optica.calls.Load() != 1 {
		t.Fatalf("optica journal calls=%d", optica.calls.Load())
	}
	if reqs := optica.requests(); len(reqs[0].VenueISSNs) != 2 {
		t.Fatalf("optica journal ISSNs=%v", reqs[0].VenueISSNs)
	}
	if cambridge.calls.Load() != 1 {
		t.Fatalf("cambridge calls=%d", cambridge.calls.Load())
	}
	if hplpb.calls.Load() != 0 {
		t.Fatalf("hplpb should not match selected platforms, calls=%d", hplpb.calls.Load())
	}
	if sci.calls.Load() != 0 {
		t.Fatalf("sciengine should not match selected platforms, calls=%d", sci.calls.Load())
	}
	// Crossref/OpenAlex get all ISSNs in one job each.
	crReqs := crossref.requests()
	if len(crReqs) != 1 || len(crReqs[0].VenueISSNs) < 3 {
		t.Fatalf("crossref issns = %#v", crReqs)
	}

	// No venue filter: arxiv runs once; platform providers run once.
	arx.calls.Store(0)
	cambridge.calls.Store(0)
	out2, err := svc.Search(context.Background(), SearchInput{Query: "photon", Sources: []domain.Provider{domain.ProviderArXiv, domain.ProviderCambridge}})
	if err != nil {
		t.Fatal(err)
	}
	if arx.calls.Load() != 1 || cambridge.calls.Load() != 1 {
		t.Fatalf("no-venue calls arxiv=%d cambridge=%d", arx.calls.Load(), cambridge.calls.Load())
	}
	if len(out.Works) == 0 || len(out2.Works) == 0 {
		t.Fatalf("expected works out=%d out2=%d", len(out.Works), len(out2.Works))
	}
}

func TestSearchCursorRoundtripAndMalformed(t *testing.T) {
	crossref := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		if req.Cursor == "page2" {
			return provider.SearchPage{Works: []domain.Work{{Title: "p2", DOI: "10.1000/p2"}}}, nil
		}
		return provider.SearchPage{
			Works:      []domain.Work{{Title: "p1", DOI: "10.1000/p1"}},
			NextCursor: "page2",
		}, nil
	}}
	svc, err := New(baseOpts(t, crossref))
	if err != nil {
		t.Fatal(err)
	}
	page1, err := svc.Search(context.Background(), SearchInput{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if page1.NextCursor == "" {
		t.Fatal("expected next cursor")
	}
	if !strings.HasPrefix(page1.NextCursor, searchCursorVersion+".") || strings.Contains(page1.NextCursor, "page2") {
		t.Fatalf("expected an opaque versioned cursor: %q", page1.NextCursor)
	}
	page2, err := svc.Search(context.Background(), SearchInput{Query: "q", Cursor: page1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Works) != 1 || page2.Works[0].Title != "p2" {
		t.Fatalf("page2 = %#v", page2.Works)
	}
	bad := page1.NextCursor + "forged"
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Cursor: bad}); err == nil {
		t.Fatal("expected malformed cursor error")
	}
}

func TestSearchPartialFailuresAndMerge(t *testing.T) {
	ok := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{
			{
				Title: "Same", DOI: "10.1000/same", Year: 2022, CitationCount: 1,
				ProviderRecords: []domain.ProviderRecord{{Provider: domain.ProviderCrossref, OriginalID: "c1"}},
				Provenance:      map[string][]domain.FieldSource{"title": {{Provider: domain.ProviderCrossref, RecordID: "c1"}}},
			},
		}}, nil
	}}
	fail := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{}, apperr.New(apperr.CodeRateLimited, "secret=abc&token=xyz https://example.com/x?key=1")
	}}
	ok2 := &fakeSearcher{name: domain.ProviderArXiv, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{
			{
				Title: "Same", DOI: "10.1000/same", Year: 2022, CitationCount: 5,
				ProviderRecords: []domain.ProviderRecord{{Provider: domain.ProviderArXiv, OriginalID: "a1"}},
				Provenance:      map[string][]domain.FieldSource{"title": {{Provider: domain.ProviderArXiv, RecordID: "a1"}}},
			},
		}}, nil
	}}
	svc, err := New(baseOpts(t, ok, fail, ok2))
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.Search(context.Background(), SearchInput{Query: "q", Sort: sortCitations})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failures) != 1 {
		t.Fatalf("failures=%#v", out.Failures)
	}
	if out.Failures[0].Code != apperr.CodeRateLimited {
		t.Fatalf("code=%s", out.Failures[0].Code)
	}
	if strings.Contains(out.Failures[0].Message, "secret") || strings.Contains(out.Failures[0].Message, "https://") {
		t.Fatalf("message leaked secrets: %q", out.Failures[0].Message)
	}
	if out.Failures[0].Message != "provider search failed" {
		t.Fatalf("message=%q", out.Failures[0].Message)
	}
	if len(out.Works) != 1 {
		t.Fatalf("expected merged one work, got %d", len(out.Works))
	}
	if out.Works[0].CitationCount != 5 {
		t.Fatalf("citation merge = %d", out.Works[0].CitationCount)
	}
	if len(out.Works[0].ProviderRecords) != 2 {
		t.Fatalf("provider records = %#v", out.Works[0].ProviderRecords)
	}
	if len(out.Works[0].Provenance["title"]) != 2 {
		t.Fatalf("provenance = %#v", out.Works[0].Provenance)
	}
}

func TestAnonymousSearchPauseIsActionable(t *testing.T) {
	failure := providerFailure(domain.ProviderOpenAlex, "search", apperr.New(apperr.CodeAnonymousSearchPaused, "token=secret"), "search failed")
	if !strings.Contains(failure.Message, "OPENALEX_API_KEY") || strings.Contains(failure.Message, "secret") {
		t.Fatalf("unexpected diagnostic: %+v", failure)
	}
}

func TestSearchCacheHitAndNoCacheOnFailure(t *testing.T) {
	calls := atomic.Int32{}
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		n := calls.Add(1)
		if n == 1 {
			return provider.SearchPage{Works: []domain.Work{{Title: "ok", DOI: "10.1000/ok"}}}, nil
		}
		return provider.SearchPage{}, errors.New("should not be called")
	}}
	cache := &memCache{}
	opts := baseOpts(t, searcher)
	opts.Cache = cache
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	in := SearchInput{Query: "cache-me"}
	a, err := svc.Search(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if cache.puts != 1 {
		t.Fatalf("puts=%d", cache.puts)
	}
	b, err := svc.Search(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit without second search, calls=%d", calls.Load())
	}
	if len(a.Works) != 1 || len(b.Works) != 1 || a.Works[0].DOI != b.Works[0].DOI {
		t.Fatalf("cache mismatch a=%#v b=%#v", a, b)
	}

	// Partial failure must not be cached.
	failSearcher := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "down")
	}}
	cache2 := &memCache{}
	opts2 := baseOpts(t, searcher, failSearcher)
	opts2.Cache = cache2
	// Reset searcher call path: first searcher still succeeds.
	calls.Store(0)
	searcher.fn = func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		calls.Add(1)
		return provider.SearchPage{Works: []domain.Work{{Title: "x", DOI: "10.1000/x"}}}, nil
	}
	svc2, err := New(opts2)
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc2.Search(context.Background(), SearchInput{Query: "partial"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failures) == 0 {
		t.Fatal("expected failure")
	}
	if cache2.puts != 0 {
		t.Fatalf("must not cache failures, puts=%d", cache2.puts)
	}

	// Cache infra failure does not fail search.
	cache3 := &memCache{failG: true, failP: true}
	opts3 := baseOpts(t, &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{{Title: "y", DOI: "10.1000/y"}}}, nil
	}})
	opts3.Cache = cache3
	svc3, err := New(opts3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc3.Search(context.Background(), SearchInput{Query: "infra"}); err != nil {
		t.Fatalf("cache infra should not fail search: %v", err)
	}
}

func TestSearchSortAndLimitClamp(t *testing.T) {
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		return provider.SearchPage{Works: []domain.Work{
			{Title: "B", DOI: "10.1000/b", Year: 2010, CitationCount: 2},
			{Title: "A", DOI: "10.1000/a", Year: 2020, CitationCount: 1},
			{Title: "C", DOI: "10.1000/c", Year: 2015, CitationCount: 9},
		}}, nil
	}}
	svc, err := New(baseOpts(t, searcher))
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.Search(context.Background(), SearchInput{Query: "q", Sort: sortYear, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(searcher.requests()) == 0 || searcher.requests()[0].Limit != 100 {
		t.Fatalf("limit not clamped to 100, got %#v", searcher.requests())
	}
	if len(out.Works) != 3 || out.Works[0].Year != 2020 {
		t.Fatalf("year sort = %#v", out.Works)
	}
	out2, err := svc.Search(context.Background(), SearchInput{Query: "q", Sort: sortCitations, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(out2.Works) != 2 || out2.Works[0].CitationCount != 9 {
		t.Fatalf("citations sort/limit = %#v", out2.Works)
	}
}

func TestGetPaperIdentifiers(t *testing.T) {
	doiA := &fakeDetailer{name: domain.ProviderCrossref, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{
			Title: "T", DOI: doi, CitationCount: 1,
			ProviderRecords: []domain.ProviderRecord{{Provider: domain.ProviderCrossref, OriginalID: "c"}},
			Provenance:      map[string][]domain.FieldSource{"title": {{Provider: domain.ProviderCrossref}}},
		}, nil
	}}
	doiB := &fakeDetailer{name: domain.ProviderOpenAlex, fn: func(_ context.Context, doi string) (domain.Work, error) {
		return domain.Work{
			Title: "T longer title", DOI: doi, CitationCount: 4,
			ProviderRecords: []domain.ProviderRecord{{Provider: domain.ProviderOpenAlex, OriginalID: "o"}},
			Provenance:      map[string][]domain.FieldSource{"title": {{Provider: domain.ProviderOpenAlex}}},
		}, nil
	}}
	oa := &fakeOpenAlex{fn: func(_ context.Context, id string) (domain.Work, error) {
		return domain.Work{ID: "openalex:" + id, Title: "OA"}, nil
	}}
	ieee := &fakeIEEE{fn: func(_ context.Context, id string) (domain.Work, error) {
		return domain.Work{ID: "ieee:" + id, Title: "IEEE", VenueISSNs: []string{"0018-9197"}}, nil
	}}
	arx := &fakeArXiv{fn: func(_ context.Context, id string) (domain.Work, error) {
		return domain.Work{ID: "arxiv:" + id, Title: "ARX"}, nil
	}}
	opts := baseOpts(t)
	opts.DOIResolvers = []provider.Detailer{doiA, doiB}
	opts.OpenAlex = oa
	opts.IEEE = ieee
	opts.ArXiv = arx
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	// Exactly one identifier.
	if _, err := svc.GetPaper(context.Background(), Identifier{DOI: "10.1000/x", IEEEID: "1"}); err == nil {
		t.Fatal("expected multi-id error")
	}
	if _, err := svc.GetPaper(context.Background(), Identifier{}); err == nil {
		t.Fatal("expected empty id error")
	}

	w, err := svc.GetPaper(context.Background(), Identifier{DOI: "https://doi.org/10.1000/X"})
	if err != nil {
		t.Fatal(err)
	}
	if w.CitationCount != 4 || len(w.ProviderRecords) != 2 {
		t.Fatalf("doi merge = %#v", w)
	}

	w, err = svc.GetPaper(context.Background(), Identifier{InternalID: "doi:10.1000/Y"})
	if err != nil {
		t.Fatal(err)
	}
	if w.DOI != "10.1000/y" {
		t.Fatalf("internal doi = %#v", w)
	}

	w, err = svc.GetPaper(context.Background(), Identifier{InternalID: "openalex:W123"})
	if err != nil {
		t.Fatal(err)
	}
	if w.Title != "OA" {
		t.Fatalf("openalex = %#v", w)
	}
	w, err = svc.GetPaper(context.Background(), Identifier{InternalID: "ieee:99"})
	if err != nil {
		t.Fatal(err)
	}
	if w.Title != "IEEE" || w.VenueID != "ieee-jqe" {
		t.Fatalf("ieee = %#v", w)
	}
	w, err = svc.GetPaper(context.Background(), Identifier{InternalID: "arxiv:1234.5678"})
	if err != nil {
		t.Fatal(err)
	}
	if w.Title != "ARX" {
		t.Fatalf("arxiv = %#v", w)
	}

	// Missing getter.
	opts2 := baseOpts(t)
	svc2, err := New(opts2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.GetPaper(context.Background(), Identifier{OpenAlexID: "W1"}); err == nil || apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("missing openalex getter: %v", err)
	}

	// All DOI resolvers fail.
	opts3 := baseOpts(t)
	opts3.DOIResolvers = []provider.Detailer{
		&fakeDetailer{name: domain.ProviderCrossref, fn: func(context.Context, string) (domain.Work, error) {
			return domain.Work{}, apperr.New(apperr.CodeNotFound, "nope")
		}},
		&fakeDetailer{name: domain.ProviderOpenAlex, fn: func(context.Context, string) (domain.Work, error) {
			return domain.Work{}, apperr.New(apperr.CodeNotFound, "nope")
		}},
	}
	svc3, err := New(opts3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc3.GetPaper(context.Background(), Identifier{DOI: "10.1000/missing"}); err == nil || apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("all fail: %v", err)
	}
}

func TestFindFullTextPartialRankDedupe(t *testing.T) {
	finderOK := &fakeFinder{name: domain.ProviderUnpaywall, fn: func(_ context.Context, doi string) ([]domain.FullTextCandidate, error) {
		return []domain.FullTextCandidate{
			{
				Provider: domain.ProviderUnpaywall, URL: "https://example.com/a.pdf",
				Version: domain.VersionPublished, Rights: domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth: domain.AuthNone, Confidence: 0.9,
			},
			// duplicate key
			{
				Provider: domain.ProviderUnpaywall, URL: "https://example.com/a.pdf",
				Version: domain.VersionPublished, Rights: domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth: domain.AuthNone, Confidence: 0.5,
			},
		}, nil
	}}
	finderFail := &fakeFinder{name: domain.ProviderIEEE, fn: func(context.Context, string) ([]domain.FullTextCandidate, error) {
		return nil, apperr.New(apperr.CodeAuthRequired, "need key secret=1")
	}}
	opts := baseOpts(t)
	opts.FullTextFinders = []provider.FullTextFinder{finderOK, finderFail}
	opts.Credentials = access.Credentials{
		domain.ProviderUnpaywall: {domain.AuthNone: true},
	}
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	work := domain.Work{
		ID:  "doi:10.1000/ft",
		DOI: "10.1000/ft",
		FullTextCandidates: []domain.FullTextCandidate{
			{
				Provider: domain.ProviderArXiv, URL: "https://arxiv.org/pdf/1.pdf",
				Version: domain.VersionPreprint, Rights: domain.RightsStatus{Access: domain.AccessFreeToRead},
				Auth: domain.AuthNone, Confidence: 0.7,
			},
		},
	}
	svc.registerCandidates(work.ID, work.FullTextCandidates)
	out, err := svc.FindFullText(context.Background(), work, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Failures) != 1 || out.Failures[0].Message != "provider fulltext lookup failed" {
		t.Fatalf("failures=%#v", out.Failures)
	}
	if strings.Contains(out.Failures[0].Message, "secret") {
		t.Fatal("leaked secret")
	}
	// work candidate + one unique unpaywall
	if len(out.Candidates) != 2 {
		t.Fatalf("candidates=%#v", out.Candidates)
	}
	// Rank: open license published before free-to-read preprint.
	if out.Candidates[0].Provider != domain.ProviderUnpaywall {
		t.Fatalf("rank order = %#v", out.Candidates)
	}

	// Without DOI, finders should not run.
	out2, err := svc.FindFullText(context.Background(), domain.Work{Title: "no-doi", FullTextCandidates: work.FullTextCandidates}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(out2.Candidates) != 0 || len(out2.Failures) != 0 {
		t.Fatalf("no-doi path = %#v", out2)
	}
}

func TestDownloadPDFAndStatusDefensive(t *testing.T) {
	dl := &fakeDownloader{}
	opts := baseOpts(t)
	opts.Downloader = dl
	opts.Credentials = access.Credentials{
		domain.ProviderIEEE: {domain.AuthAPIKey: true},
	}
	opts.Statuses = []ProviderStatus{
		{Provider: domain.ProviderIEEE, Enabled: true, MissingCredentials: []string{"api_key"}},
		{Provider: domain.ProviderArXiv, Enabled: true},
	}
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	// Status defensive copy + stable order.
	st := svc.Status()
	if len(st) != 2 {
		t.Fatalf("status len=%d", len(st))
	}
	// arxiv before ieee alphabetically
	if st[0].Provider != domain.ProviderArXiv {
		t.Fatalf("order=%v %v", st[0].Provider, st[1].Provider)
	}
	st[0].MissingCredentials = append(st[0].MissingCredentials, "mutated")
	st[1].MissingCredentials[0] = "mutated"
	st2 := svc.Status()
	if len(st2[1].MissingCredentials) != 1 || st2[1].MissingCredentials[0] != "api_key" {
		t.Fatalf("status not defensive: %#v", st2)
	}

	// ListVenues defensive via registry.
	venues := svc.ListVenues("")
	if len(venues) == 0 {
		t.Fatal("expected venues")
	}
	venues[0].Name = "mutated"
	if svc.ListVenues("")[0].Name == "mutated" {
		t.Fatal("venues not defensive")
	}

	// Download with empty filename derives something.pdf
	firstCandidate := domain.FullTextCandidate{URL: "https://x/a.pdf"}
	svc.registerCandidates("doi:10.1000/abc", []domain.FullTextCandidate{firstCandidate})
	rec, err := svc.DownloadPDF(context.Background(), "doi:10.1000/abc", firstCandidate, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.WorkID != "doi:10.1000/abc" {
		t.Fatalf("record=%#v", rec)
	}
	dl.mu.Lock()
	name := dl.lastName
	cred := dl.lastCred
	dl.mu.Unlock()
	if !strings.HasSuffix(name, ".pdf") {
		t.Fatalf("filename=%q", name)
	}
	if !cred.Has(domain.ProviderIEEE, domain.AuthAPIKey) {
		t.Fatalf("credentials not passed: %#v", cred)
	}
	// Mutating returned creds map shouldn't affect service (download path clones).
	cred[domain.ProviderIEEE][domain.AuthAPIKey] = false
	secondCandidate := domain.FullTextCandidate{URL: "https://x/b.pdf"}
	svc.registerCandidates("work-1", []domain.FullTextCandidate{secondCandidate})
	rec2, err := svc.DownloadPDF(context.Background(), "work-1", secondCandidate, "custom.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if rec2.ID == "" {
		t.Fatal("expected record")
	}
	dl.mu.Lock()
	if dl.lastName != "custom.pdf" {
		t.Fatalf("custom name=%q", dl.lastName)
	}
	dl.mu.Unlock()

	_, err = svc.DownloadPDF(context.Background(), "forged-work", domain.FullTextCandidate{
		Provider: domain.ProviderIEEE,
		URL:      "http://127.0.0.1/private",
		Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
		Auth:     domain.AuthNone,
	}, "forged.pdf")
	if apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("forged candidate code=%q err=%v", apperr.CodeOf(err), err)
	}

	// Raw/URL DOI work_id values normalize to doi:<normalized> before registry lookup.
	rawCandidate := domain.FullTextCandidate{URL: "https://x/raw.pdf"}
	svc.registerCandidates("doi:10.1000/rawdoi", []domain.FullTextCandidate{rawCandidate})
	recRaw, err := svc.DownloadPDF(context.Background(), "https://doi.org/10.1000/rawdoi", rawCandidate, "raw.pdf")
	if err != nil {
		t.Fatalf("raw DOI work_id: %v", err)
	}
	if recRaw.WorkID != "doi:10.1000/rawdoi" {
		t.Fatalf("raw DOI record work_id=%q", recRaw.WorkID)
	}
	dl.mu.Lock()
	if dl.lastName != "raw.pdf" {
		t.Fatalf("raw DOI filename=%q", dl.lastName)
	}
	dl.mu.Unlock()
}

func TestSearchContextCancellation(t *testing.T) {
	started := make(chan struct{})
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(ctx context.Context, _ provider.SearchRequest) (provider.SearchPage, error) {
		close(started)
		<-ctx.Done()
		return provider.SearchPage{}, ctx.Err()
	}}
	svc, err := New(baseOpts(t, searcher))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan SearchOutput, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := svc.Search(ctx, SearchInput{Query: "q"})
		done <- out
		errCh <- err
	}()
	<-started
	cancel()
	out := <-done
	err = <-errCh
	if err != nil {
		t.Fatalf("search should return partial results envelope, not hard fail: %v", err)
	}
	if len(out.Failures) != 1 {
		t.Fatalf("expected cancellation failure, got %#v", out)
	}
}

func TestSearchSourceNotConfigured(t *testing.T) {
	svc, err := New(baseOpts(t, &fakeSearcher{name: domain.ProviderCrossref}))
	if err != nil {
		t.Fatal(err)
	}
	// Request IEEE which is not registered.
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q", Sources: []domain.Provider{domain.ProviderIEEE}}); err == nil {
		t.Fatal("expected unconfigured source error")
	}
}

func TestCursorBoundedAndQueryBound(t *testing.T) {
	in := normalizedSearch{Query: "one"}
	var cursors searchCursors
	token, err := cursors.save(requestFingerprint(in), []byte(`{"Jobs":{"a":{"Next":"1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	in.Cursor = token
	for range 2 {
		state, err := cursors.load(in)
		if err != nil || state.Jobs["a"].Next != "1" {
			t.Fatalf("replay: %+v %v", state, err)
		}
		delete(state.Jobs, "a")
	}
	in.Query = "other"
	if _, err := cursors.load(in); apperr.CodeOf(err) != apperr.CodeInvalidCursor {
		t.Fatalf("expected query mismatch: %v", err)
	}
	entry := cursors.entries[token]
	entry.expires = time.Now().Add(-time.Second)
	cursors.entries[token] = entry
	for range maxCursorCount {
		_, _ = cursors.save("other", []byte(`{}`))
	}
	if len(cursors.entries) != maxCursorCount || cursors.bytes != maxCursorCount*2 {
		t.Fatalf("unbounded cursor storage: %d entries %d bytes", len(cursors.entries), cursors.bytes)
	}
	if _, err := cursors.load(in); apperr.CodeOf(err) != apperr.CodeCursorResetRequired {
		t.Fatalf("expected reset for evicted state: %v", err)
	}
}

func TestSearchDefaultLimit(t *testing.T) {
	var got int
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		got = req.Limit
		return provider.SearchPage{}, nil
	}}
	svc, err := New(baseOpts(t, searcher))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Search(context.Background(), SearchInput{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if got != 25 {
		t.Fatalf("default limit=%d", got)
	}
}

// Ensure helper symbols used only in tests compile cleanly when sorting statuses.
func TestStatusSortStable(t *testing.T) {
	opts := baseOpts(t)
	opts.Statuses = []ProviderStatus{
		{Provider: "z", Message: "2"},
		{Provider: "z", Message: "1"},
		{Provider: "a"},
	}
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	st := svc.Status()
	keys := make([]string, len(st))
	for i, s := range st {
		keys[i] = fmt.Sprintf("%s:%s", s.Provider, s.Message)
	}
	if !sort.StringsAreSorted(keys) {
		t.Fatalf("unsorted %#v", keys)
	}
}

func TestResearchRunDrainsPagesAndReportsCoverage(t *testing.T) {
	calls := 0
	searcher := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		calls++
		switch req.Cursor {
		case "":
			return provider.SearchPage{
				Works:      []domain.Work{{Title: "one", DOI: "10.1000/one"}, {Title: "dup", DOI: "10.1000/dup"}},
				NextCursor: "2", Total: 3, Scanned: 2,
			}, nil
		case "2":
			return provider.SearchPage{
				Works: []domain.Work{{Title: "dup", DOI: "10.1000/dup"}, {Title: "three", DOI: "10.1000/three"}},
				Total: 3, Scanned: 2,
			}, nil
		default:
			return provider.SearchPage{}, fmt.Errorf("unexpected cursor %q", req.Cursor)
		}
	}}
	store, err := storage.Open(t.TempDir()+"/research.db", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	opts := baseOpts(t, searcher)
	opts.Research = store
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.StartResearch(context.Background(), ResearchStartInput{Query: "laser", MaxRequests: 1, IdempotencyKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	if started.UniqueWorks != 2 || !started.CanContinue {
		t.Fatalf("start = %+v", started)
	}
	cont, err := svc.ContinueResearch(context.Background(), ResearchContinueInput{RunID: started.RunID, StepID: "s2", MaxRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	if cont.State != researchStateExhausted || cont.UniqueWorks != 3 {
		t.Fatalf("continue = %+v", cont)
	}
	results, err := svc.ResearchResults(context.Background(), started.RunID, "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if results.Total != 3 {
		t.Fatalf("results=%+v", results)
	}
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
}
