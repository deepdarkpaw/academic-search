package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	cursors map[string]string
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

	resolved := make([]resolvedVenue, 0, len(venues))
	seenVenue := make(map[string]struct{}, len(venues))
	for _, raw := range venues {
		v, ok := s.venues.Resolve(raw)
		if !ok {
			return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "unknown venue")
		}
		if _, dup := seenVenue[v.ID]; dup {
			continue
		}
		seenVenue[v.ID] = struct{}{}
		resolved = append(resolved, resolvedVenue{
			Venue: v,
			ISSNs: append([]string(nil), v.ISSNs...),
		})
	}

	sources, err := s.resolveSources(in.Sources)
	if err != nil {
		return normalizedSearch{}, nil, err
	}

	cursors, err := decodeCursorMap(in.Cursor)
	if err != nil {
		return normalizedSearch{}, nil, err
	}

	return normalizedSearch{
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
		cursors:        cursors,
	}, resolved, nil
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
	strictVenue := len(resolved) > 0
	allISSNs := collectISSNs(resolved)

	jobs := make([]searchJob, 0, 16)
	for _, p := range in.Sources {
		searcher, ok := s.searchers[p]
		if !ok {
			continue
		}
		switch p {
		case domain.ProviderCrossref, domain.ProviderOpenAlex:
			key := string(p)
			jobs = append(jobs, searchJob{
				Key:      key,
				Provider: p,
				Searcher: searcher,
				Request: provider.SearchRequest{
					Query:          in.Query,
					VenueISSNs:     append([]string(nil), allISSNs...),
					Authors:        append([]string(nil), in.Authors...),
					FromYear:       in.FromYear,
					ToYear:         in.ToYear,
					OpenAccessOnly: in.OpenAccessOnly,
					Limit:          in.Limit,
					Cursor:         in.cursors[key],
				},
			})

		case domain.ProviderIEEE, domain.ProviderOptica:
			// Fan out one job per ISSN (adapters accept one journal identity).
			if !strictVenue {
				// Without venue filter still run once with empty ISSN list.
				key := string(p)
				jobs = append(jobs, searchJob{
					Key:      key,
					Provider: p,
					Searcher: searcher,
					Request: provider.SearchRequest{
						Query:          in.Query,
						Authors:        append([]string(nil), in.Authors...),
						FromYear:       in.FromYear,
						ToYear:         in.ToYear,
						OpenAccessOnly: in.OpenAccessOnly,
						Limit:          in.Limit,
						Cursor:         in.cursors[key],
					},
				})
				continue
			}
			platform := platformForProvider(p)
			for _, rv := range resolved {
				if !venueHasPlatform(rv.Venue, platform) {
					continue
				}
				for _, issn := range rv.ISSNs {
					key := string(p) + ":" + rv.Venue.ID + ":" + issn
					jobs = append(jobs, searchJob{
						Key:      key,
						Provider: p,
						Searcher: searcher,
						Request: provider.SearchRequest{
							Query:          in.Query,
							VenueISSNs:     []string{issn},
							Authors:        append([]string(nil), in.Authors...),
							FromYear:       in.FromYear,
							ToYear:         in.ToYear,
							OpenAccessOnly: in.OpenAccessOnly,
							Limit:          in.Limit,
							Cursor:         in.cursors[key],
						},
					})
				}
			}

		case domain.ProviderCambridge, domain.ProviderHPLPB, domain.ProviderSciEngine, domain.ProviderOpticsJournal:
			platform := platformForProvider(p)
			if !strictVenue {
				key := string(p)
				jobs = append(jobs, searchJob{
					Key:      key,
					Provider: p,
					Searcher: searcher,
					Request: provider.SearchRequest{
						Query:          in.Query,
						Authors:        append([]string(nil), in.Authors...),
						FromYear:       in.FromYear,
						ToYear:         in.ToYear,
						OpenAccessOnly: in.OpenAccessOnly,
						Limit:          in.Limit,
						Cursor:         in.cursors[key],
					},
				})
				continue
			}
			// Only selected venues whose platform matches.
			matched := false
			for _, rv := range resolved {
				if venueHasPlatform(rv.Venue, platform) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			// One job for the platform searcher with matching venue ISSNs.
			issns := make([]string, 0)
			for _, rv := range resolved {
				if venueHasPlatform(rv.Venue, platform) {
					issns = append(issns, rv.ISSNs...)
				}
			}
			key := string(p)
			jobs = append(jobs, searchJob{
				Key:      key,
				Provider: p,
				Searcher: searcher,
				Request: provider.SearchRequest{
					Query:          in.Query,
					VenueISSNs:     uniqueStrings(issns),
					Authors:        append([]string(nil), in.Authors...),
					FromYear:       in.FromYear,
					ToYear:         in.ToYear,
					OpenAccessOnly: in.OpenAccessOnly,
					Limit:          in.Limit,
					Cursor:         in.cursors[key],
				},
			})

		case domain.ProviderArXiv:
			// arXiv only when no strict venue filter.
			if strictVenue {
				continue
			}
			key := string(p)
			jobs = append(jobs, searchJob{
				Key:      key,
				Provider: p,
				Searcher: searcher,
				Request: provider.SearchRequest{
					Query:          in.Query,
					Authors:        append([]string(nil), in.Authors...),
					FromYear:       in.FromYear,
					ToYear:         in.ToYear,
					OpenAccessOnly: in.OpenAccessOnly,
					Limit:          in.Limit,
					Cursor:         in.cursors[key],
				},
			})

		default:
			// Generic searcher path: single job with all ISSNs.
			key := string(p)
			jobs = append(jobs, searchJob{
				Key:      key,
				Provider: p,
				Searcher: searcher,
				Request: provider.SearchRequest{
					Query:          in.Query,
					VenueISSNs:     append([]string(nil), allISSNs...),
					Authors:        append([]string(nil), in.Authors...),
					FromYear:       in.FromYear,
					ToYear:         in.ToYear,
					OpenAccessOnly: in.OpenAccessOnly,
					Limit:          in.Limit,
					Cursor:         in.cursors[key],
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
			page, err := job.Searcher.Search(ctx, job.Request)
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
	next := make(map[string]string)

	// Preserve job order for relevance.
	for _, res := range results {
		if res.Err != nil {
			failures = append(failures, providerFailure(res.Provider, "search", res.Err, "provider search failed"))
			continue
		}
		if len(res.Page.Works) > 0 {
			works = append(works, res.Page.Works...)
		}
		if c := strings.TrimSpace(res.Page.NextCursor); c != "" {
			next[res.Key] = c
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
		NextCursor: encodeCursorMap(next),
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
	return "search:" + hex.EncodeToString(sum[:])
}

func decodeCursorMap(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, apperr.New(apperr.CodeInvalidArgument, "malformed cursor")
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, apperr.New(apperr.CodeInvalidArgument, "malformed cursor")
	}
	if m == nil {
		m = map[string]string{}
	}
	// Drop empty values.
	out := make(map[string]string, len(m))
	for k, v := range m {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

func encodeCursorMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	// Deterministic key order for stable opaque cursors.
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	ordered := make(map[string]string, len(keys))
	for _, k := range keys {
		ordered[k] = m[k]
	}
	raw, err := json.Marshal(ordered)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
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
