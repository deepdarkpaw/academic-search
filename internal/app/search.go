package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

// Search validates input, fans out provider jobs, merges works, and returns
// partial failures without failing the whole request when any job succeeds.
func (s *Service) Search(ctx context.Context, in SearchInput) (SearchOutput, error) {
	if s == nil {
		return SearchOutput{}, apperr.New(apperr.CodeInternal, "service is nil")
	}
	normalized, resolved, err := s.normalizeSearchInput(in)
	if err != nil {
		return SearchOutput{}, err
	}

	// Optional cache lookup (only successful full pages are stored).
	cacheKey := ""
	if s.cache != nil {
		cacheKey = searchCacheKey(normalized)
		if raw, ok, cerr := s.cache.GetCache(ctx, cacheKey); cerr == nil && ok {
			var cached SearchOutput
			if json.Unmarshal(raw, &cached) == nil && len(cached.Failures) == 0 {
				s.registerSearchCandidates(cached.Works)
				return cloneSearchOutput(cached), nil
			}
		}
		// Cache infrastructure failures are ignored for the search path.
	}

	jobs, err := s.buildSearchJobs(normalized, resolved)
	if err != nil {
		return SearchOutput{}, err
	}
	if len(jobs) == 0 {
		return SearchOutput{}, apperr.New(apperr.CodeInvalidArgument, "no search jobs could be built for the request")
	}

	results := s.runSearchJobs(ctx, jobs)
	out := s.mergeSearchResults(normalized, jobs, results)
	s.registerSearchCandidates(out.Works)

	if s.cache != nil && cacheKey != "" && len(out.Failures) == 0 {
		if raw, merr := json.Marshal(out); merr == nil {
			_ = s.cache.PutCache(ctx, cacheKey, domain.Provider(cacheProviderKey), raw, s.cacheTTL)
		}
	}
	return cloneSearchOutput(out), nil
}

type normalizedSearch struct {
	Query          string
	Venues         []string
	Authors        []string
	FromYear       int
	ToYear         int
	OpenAccessOnly bool
	Sources        []domain.Provider
	Sort           string
	Limit          int
	Cursor         string
	// decoded cursors keyed by job key
	cursors map[string]jobCursor
}

type resolvedVenue struct {
	Venue domain.Venue
	ISSNs []string
}

type searchJob struct {
	Key      string
	Provider domain.Provider
	Searcher provider.Searcher
	Request  provider.SearchRequest
}

type searchJobResult struct {
	Key      string
	Provider domain.Provider
	Page     provider.SearchPage
	Err      error
}

func (s *Service) normalizeSearchInput(in SearchInput) (normalizedSearch, []resolvedVenue, error) {
	query := strings.TrimSpace(in.Query)
	venues := compactStrings(in.Venues)
	authors := compactStrings(in.Authors)
	if query == "" && len(venues) == 0 && len(authors) == 0 {
		return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "query, venues, or authors is required")
	}
	if in.FromYear < 0 || in.ToYear < 0 {
		return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "years must be non-negative")
	}
	if in.FromYear > 0 && in.ToYear > 0 && in.FromYear > in.ToYear {
		return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "from_year must be less than or equal to to_year")
	}

	sortMode := strings.TrimSpace(strings.ToLower(in.Sort))
	if sortMode == "" {
		sortMode = sortRelevance
	}
	switch sortMode {
	case sortRelevance, sortYear, sortCitations:
	default:
		return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "sort must be relevance, year, or citations")
	}

	limit := in.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	resolved, err := s.resolveSearchVenues(venues)
	if err != nil {
		return normalizedSearch{}, nil, err
	}

	sources, err := s.resolveSources(in.Sources)
	if err != nil {
		return normalizedSearch{}, nil, err
	}

	n := normalizedSearch{
		Query:          query,
		Venues:         venueIDs(resolved),
		Authors:        authors,
		FromYear:       in.FromYear,
		ToYear:         in.ToYear,
		OpenAccessOnly: in.OpenAccessOnly,
		Sources:        sources,
		Sort:           sortMode,
		Limit:          limit,
		Cursor:         strings.TrimSpace(in.Cursor),
	}
	cursors, err := decodeSearchCursor(in.Cursor, requestFingerprint(n))
	if err != nil {
		return normalizedSearch{}, nil, err
	}
	n.cursors = cursors
	return n, resolved, nil
}

func (s *Service) resolveSources(requested []domain.Provider) ([]domain.Provider, error) {
	if len(requested) == 0 {
		// Default to all configured searchers in registration order.
		out := make([]domain.Provider, len(s.searcherOrder))
		copy(out, s.searcherOrder)
		return out, nil
	}
	out := make([]domain.Provider, 0, len(requested))
	seen := make(map[domain.Provider]struct{}, len(requested))
	for _, p := range requested {
		p = domain.Provider(strings.TrimSpace(string(p)))
		if p == "" {
			return nil, apperr.New(apperr.CodeInvalidArgument, "source must not be empty")
		}
		if p == domain.ProviderUnpaywall {
			return nil, apperr.New(apperr.CodeInvalidArgument, "unpaywall is not a search source")
		}
		if _, ok := s.searchers[p]; !ok {
			return nil, apperr.New(apperr.CodeInvalidArgument, "unknown or unconfigured source")
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "no valid sources")
	}
	return out, nil
}

func (s *Service) buildSearchJobs(in normalizedSearch, resolved []resolvedVenue) ([]searchJob, error) {
	jobs := make([]searchJob, 0, len(in.Sources))
	for _, p := range in.Sources {
		searcher, ok := s.searchers[p]
		if !ok {
			continue
		}
		for _, scope := range venueSearchScopes(p, resolved) {
			jobs = append(jobs, searchJob{
				Key:      scope.key,
				Provider: p,
				Searcher: searcher,
				Request: provider.SearchRequest{
					Query:          in.Query,
					VenueISSNs:     append([]string(nil), scope.issns...),
					Authors:        append([]string(nil), in.Authors...),
					FromYear:       in.FromYear,
					ToYear:         in.ToYear,
					OpenAccessOnly: in.OpenAccessOnly,
					Limit:          in.Limit,
					Cursor:         jobInputCursor(in.cursors, scope.key),
				},
			})
		}
	}
	return jobs, nil
}

func (s *Service) runSearchJobs(ctx context.Context, jobs []searchJob) []searchJobResult {
	out := make([]searchJobResult, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func(i int, job searchJob) {
			defer wg.Done()
			var page provider.SearchPage
			var err error
			run := func(ctx context.Context) error {
				page, err = job.Searcher.Search(ctx, job.Request)
				return err
			}
			if s.executor != nil {
				_ = s.executor.Run(ctx, job.Provider, run)
			} else {
				_ = run(ctx)
			}
			out[i] = searchJobResult{
				Key:      job.Key,
				Provider: job.Provider,
				Page:     page,
				Err:      err,
			}
		}(i, job)
	}
	wg.Wait()
	return out
}

func (s *Service) mergeSearchResults(in normalizedSearch, jobs []searchJob, results []searchJobResult) SearchOutput {
	works := make([]domain.Work, 0)
	failures := make([]ProviderFailure, 0)
	next := make(map[string]jobCursor)

	// Preserve job order for relevance.
	for _, res := range results {
		prev := in.cursors[res.Key]
		if res.Err != nil {
			failures = append(failures, providerFailure(res.Provider, "search", res.Err, "provider search failed"))
			next[res.Key] = jobCursor{Last: jobInputCursor(in.cursors, res.Key), Failed: true, Next: prev.Next}
			continue
		}
		if len(res.Page.Works) > 0 {
			works = append(works, res.Page.Works...)
		}
		if c := strings.TrimSpace(res.Page.NextCursor); c != "" {
			next[res.Key] = jobCursor{Next: c, Last: jobInputCursor(in.cursors, res.Key)}
		}
	}

	merged := domain.MergeWorks(works)
	merged = sortWorks(merged, in.Sort)
	if len(merged) > in.Limit {
		merged = merged[:in.Limit]
	}

	// Stable failure order by provider then key order of jobs.
	sort.SliceStable(failures, func(i, j int) bool {
		if failures[i].Provider != failures[j].Provider {
			return failures[i].Provider < failures[j].Provider
		}
		return failures[i].Message < failures[j].Message
	})

	return SearchOutput{
		Works:      merged,
		Failures:   failures,
		NextCursor: encodeSearchCursor(requestFingerprint(in), next),
	}
}

func sortWorks(works []domain.Work, mode string) []domain.Work {
	if len(works) == 0 {
		return works
	}
	switch mode {
	case sortYear:
		sort.SliceStable(works, func(i, j int) bool {
			if works[i].Year != works[j].Year {
				return works[i].Year > works[j].Year
			}
			return works[i].Title < works[j].Title
		})
	case sortCitations:
		sort.SliceStable(works, func(i, j int) bool {
			if works[i].CitationCount != works[j].CitationCount {
				return works[i].CitationCount > works[j].CitationCount
			}
			return works[i].Title < works[j].Title
		})
	default:
		// relevance: keep first-merged order
	}
	return works
}

func searchCacheKey(in normalizedSearch) string {
	// Canonical JSON of normalized input without opaque cursor map internals
	// other than the raw cursor string (already normalized).
	payload := struct {
		Query          string            `json:"query"`
		Venues         []string          `json:"venues"`
		Authors        []string          `json:"authors"`
		FromYear       int               `json:"from_year"`
		ToYear         int               `json:"to_year"`
		OpenAccessOnly bool              `json:"open_access_only"`
		Sources        []domain.Provider `json:"sources"`
		Sort           string            `json:"sort"`
		Limit          int               `json:"limit"`
		Cursor         string            `json:"cursor"`
	}{
		Query:          in.Query,
		Venues:         in.Venues,
		Authors:        in.Authors,
		FromYear:       in.FromYear,
		ToYear:         in.ToYear,
		OpenAccessOnly: in.OpenAccessOnly,
		Sources:        in.Sources,
		Sort:           in.Sort,
		Limit:          in.Limit,
		Cursor:         in.Cursor,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		// Extremely unlikely; fall back to a stable empty key hash of empty object.
		raw = []byte("{}")
	}
	sum := sha256.Sum256(raw)
	return "search:" + searchCursorVersion + ":" + hex.EncodeToString(sum[:])
}

func compactStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func venueIDs(resolved []resolvedVenue) []string {
	if len(resolved) == 0 {
		return nil
	}
	out := make([]string, 0, len(resolved))
	for _, rv := range resolved {
		out = append(out, rv.Venue.ID)
	}
	return out
}

func collectISSNs(resolved []resolvedVenue) []string {
	if len(resolved) == 0 {
		return nil
	}
	out := make([]string, 0)
	for _, rv := range resolved {
		out = append(out, rv.ISSNs...)
	}
	return uniqueStrings(out)
}

func venueHasPlatform(v domain.Venue, platform string) bool {
	platform = strings.TrimSpace(platform)
	if platform == "" {
		return false
	}
	for _, p := range v.Platforms {
		if strings.EqualFold(strings.TrimSpace(p), platform) {
			return true
		}
	}
	return false
}

func platformForProvider(p domain.Provider) string {
	switch p {
	case domain.ProviderIEEE:
		return "ieee-xplore"
	case domain.ProviderOptica:
		return "optica"
	case domain.ProviderCambridge:
		return "cambridge-core"
	case domain.ProviderOpticsJournal:
		return "opticsjournal"
	case domain.ProviderHPLPB:
		return "hplpb"
	case domain.ProviderSciEngine:
		return "sciengine"
	default:
		return string(p)
	}
}
