package app

import (
	"context"
	"slices"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func pageOf(next string, titles ...string) provider.SearchPage {
	p := provider.SearchPage{NextCursor: next}
	for _, title := range titles {
		p.Works = append(p.Works, domain.Work{Title: title, DOI: "10.1000/" + title})
	}
	return p
}

func TestSearchFusionDrainsUnseenHitsAndRestoresCachedContinuation(t *testing.T) {
	a := &fakeSearcher{name: domain.ProviderCrossref, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		if req.Sort != "relevance" || req.Cursor != "" {
			t.Errorf("unexpected first page request: %+v", req)
		}
		return pageOf("", "a", "b", "shared"), nil
	}}
	b := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		if req.Cursor == "more" {
			return pageOf("", "shared", "e", "f"), nil
		}
		return pageOf("more", "c", "d", "shared"), nil
	}}
	opts := baseOpts(t, a, b)
	opts.Cache = &memCache{}
	in := SearchInput{Query: "laser", Limit: 3}
	svc, _ := New(opts)
	if _, err := svc.Search(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	// The cached first page must restore its pending buffer in a fresh service.
	svc, _ = New(opts)
	var got []string
	for range 6 {
		p, err := svc.Search(t.Context(), in)
		if err != nil || len(p.Works) > in.Limit {
			t.Fatalf("page=%+v err=%v", p, err)
		}
		for _, w := range p.Works {
			got = append(got, w.Title)
		}
		in.Cursor = p.NextCursor
		if in.Cursor == "" {
			break
		}
	}
	if !slices.Equal(got, []string{"shared", "a", "c", "b", "d", "e", "f"}) || in.Cursor != "" {
		t.Fatalf("unexpected traversal: %v, cursor=%q", got, in.Cursor)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 2 {
		t.Fatalf("exhausted source restarted: %v, %v", a.requests(), b.requests())
	}
}

func TestSearchDrainsDisjointFinalPagesBeforeStopping(t *testing.T) {
	var sources []provider.Searcher
	for _, name := range []domain.Provider{domain.ProviderCrossref, domain.ProviderOpenAlex, domain.ProviderArXiv} {
		sources = append(sources, &fakeSearcher{name: name, fn: func(context.Context, provider.SearchRequest) (provider.SearchPage, error) {
			return pageOf("", string(name)+"1", string(name)+"2"), nil
		}})
	}
	svc, _ := New(baseOpts(t, sources...))
	in := SearchInput{Query: "terms", Limit: 2}
	var got []string
	for range 3 {
		out, err := svc.Search(t.Context(), in)
		if err != nil || len(out.Works) != 2 {
			t.Fatalf("page=%+v err=%v", out, err)
		}
		for _, w := range out.Works {
			got = append(got, w.Title)
		}
		in.Cursor = out.NextCursor
	}
	if !slices.Equal(got, []string{"crossref1", "openalex1", "arxiv1", "crossref2", "openalex2", "arxiv2"}) || in.Cursor != "" {
		t.Fatalf("disjoint traversal=%v, cursor=%q", got, in.Cursor)
	}
}

func TestSearchRetryDoesNotRestartFinishedSource(t *testing.T) {
	a := &fakeSearcher{name: domain.ProviderCrossref, fn: func(context.Context, provider.SearchRequest) (provider.SearchPage, error) {
		return pageOf("", "done"), nil
	}}
	b := &fakeSearcher{name: domain.ProviderOpenAlex, fn: func(_ context.Context, req provider.SearchRequest) (provider.SearchPage, error) {
		if req.Cursor == "" {
			return pageOf("retry", "first"), nil
		}
		return provider.SearchPage{}, apperr.New(apperr.CodeRateLimited, "limited")
	}}
	svc, _ := New(baseOpts(t, a, b))
	in := SearchInput{Query: "x", Limit: 2}
	for i := range 3 {
		out, err := svc.Search(t.Context(), in)
		if err != nil || (i > 0 && len(out.Failures) != 1) {
			t.Fatalf("page=%+v err=%v", out, err)
		}
		in.Cursor = out.NextCursor
	}
	if in.Cursor != "" || a.calls.Load() != 1 || b.calls.Load() != 3 || b.requests()[2].Cursor != "retry" {
		t.Fatalf("unexpected retry: %v, %v", a.requests(), b.requests())
	}
}
