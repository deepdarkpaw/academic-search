package app

import (
	"context"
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

	state, err := s.cursors.load(normalized)
	if err != nil {
		return SearchOutput{}, err
	}
	fingerprint := requestFingerprint(normalized)
	cacheKey := "search:" + searchCursorVersion + ":" + fingerprint
	// Cache a first page with its continuation, never a process-local token.
	if s.cache != nil && normalized.Cursor == "" {
		if raw, ok, err := s.cache.GetCache(ctx, cacheKey); err == nil && ok {
			var cached searchSnapshot
			if json.Unmarshal(raw, &cached) == nil {
				return s.issueSearchPage(fingerprint, cached)
			}
		}
	}

	jobs := s.buildSearchJobs(normalized, resolved, state)
	if len(jobs) == 0 && len(state.Pending) == 0 {
		return SearchOutput{}, apperr.New(apperr.CodeInvalidArgument, "no search jobs could be built for the request")
	}
	results := s.runSearchJobs(ctx, jobs)
	page := state.merge(normalized, results)
	page.CoverageNotes = coverageNotes(resolved)
	snapshot := searchSnapshot{Output: page}
	if state.hasMore() {
		snapshot.More, err = json.Marshal(state)
		if err != nil {
			return SearchOutput{}, apperr.Wrap(apperr.CodeInternal, "serialize search state", err)
		}
	}
	if s.cache != nil && normalized.Cursor == "" && len(page.Failures) == 0 {
		ttl := s.cacheTTL
		if len(snapshot.More) > 0 {
			ttl = min(ttl, searchCursorTTL)
		}
		if raw, err := json.Marshal(snapshot); err == nil {
			_ = s.cache.PutCache(ctx, cacheKey, domain.Provider(cacheProviderKey), raw, ttl)
		}
	}
	return s.issueSearchPage(fingerprint, snapshot)
}

type searchSnapshot struct {
	Output SearchOutput
	More   json.RawMessage `json:"more,omitempty"`
}

func (s *Service) issueSearchPage(query string, page searchSnapshot) (SearchOutput, error) {
	if len(page.More) != 0 {
		token, err := s.cursors.save(query, page.More)
		if err != nil {
			return SearchOutput{}, err
		}
		page.Output.NextCursor = token
	}
	s.registerSearchCandidates(page.Output.Works)
	return cloneSearchOutput(page.Output), nil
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
	if in.FromYear < 0 || in.ToYear < 0 || in.FromYear > 9999 || in.ToYear > 9999 {
		return normalizedSearch{}, nil, apperr.New(apperr.CodeInvalidArgument, "years must be between 0 and 9999")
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

	sources, err := s.resolveSources(in.Sources, resolved, in.OpenAccessOnly)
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
	return n, resolved, nil
}

func (s *Service) resolveSources(requested []domain.Provider, journals []resolvedVenue, openOnly bool) ([]domain.Provider, error) {
	if len(requested) == 0 {
		// Supplemental indexes are automatic for matching catalog journals.
		// General keyword searches only query them when explicitly requested.
		out := make([]domain.Provider, 0, len(s.searcherOrder))
		for _, p := range s.searcherOrder {
			if p == domain.ProviderJStage || p == domain.ProviderDOAJ {
				if p == domain.ProviderJStage && openOnly {
					continue
				}
				matched := false
				for _, journal := range journals {
					if venueHasPlatform(journal.Venue, string(p)) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			out = append(out, p)
		}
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

func (s *Service) buildSearchJobs(in normalizedSearch, resolved []resolvedVenue, state searchState) []searchJob {
	buffered := make(map[string]int)
	for _, hit := range state.Pending {
		buffered[hit.Job]++
	}
	jobs := make([]searchJob, 0, len(in.Sources))
	for _, p := range in.Sources {
		searcher, ok := s.searchers[p]
		if !ok {
			continue
		}
		for _, scope := range venueSearchScopes(p, resolved) {
			progress := state.Jobs[scope.key]
			// Drain relevance batches before advancing. For date/citation sort,
			// keep up to one page of lookahead in each sorted stream.
			if progress.Done || buffered[scope.key] >= in.Limit || (in.Sort == sortRelevance && len(state.Pending) >= in.Limit) {
				continue
			}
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
					Sort:           in.Sort,
					Limit:          in.Limit,
					Cursor:         progress.Next,
				},
			})
		}
	}
	return jobs
}

func (s *Service) runSearchJobs(ctx context.Context, jobs []searchJob) []searchJobResult {
	out := make([]searchJobResult, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func(i int, job searchJob) {
			defer wg.Done()
			var page provider.SearchPage
			err := s.executor.Run(ctx, job.Provider, func(ctx context.Context) error {
				var searchErr error
				page, searchErr = job.Searcher.Search(ctx, job.Request)
				return searchErr
			})
			for j := range page.Works {
				s.resolveWorkVenue(&page.Works[j])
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

func (state *searchState) hasMore() bool {
	if len(state.Pending) != 0 {
		return true
	}
	for _, job := range state.Jobs {
		if !job.Done {
			return true
		}
	}
	return false
}

func searchIdentity(w domain.Work) string {
	if doi, ok := domain.NormalizeDOI(w.DOI); ok {
		return "doi:" + doi
	}
	return w.ID
}

func (state *searchState) merge(in normalizedSearch, results []searchJobResult) SearchOutput {
	var out SearchOutput
	seen := make(map[string]bool, len(state.Seen))
	for _, id := range state.Seen {
		seen[id] = true
	}
	for _, res := range results {
		job := state.Jobs[res.Key]
		if res.Err != nil {
			failure := providerFailure(res.Provider, "search", res.Err, "provider search failed")
			out.Failures = append(out.Failures, failure)
			// Do not advertise a retry for a filter the provider cannot apply.
			job.Done, job.Failed = job.Failed || failure.Code == apperr.CodeUnsupportedFilter || failure.Code == apperr.CodeCapped, true
		} else {
			for i, w := range res.Page.Works {
				if !seen[searchIdentity(w)] {
					state.Pending = append(state.Pending, searchHit{Work: w, Provider: res.Provider, Job: res.Key, Rank: job.Offset + i + 1})
				}
			}
			job.Offset += max(len(res.Page.Works), res.Page.Scanned)
			next := strings.TrimSpace(res.Page.NextCursor)
			if res.Page.Capped {
				out.Failures = append(out.Failures, ProviderFailure{Provider: res.Provider, Operation: "search", Code: apperr.CodeCapped, Message: "source result limit reached; narrow the year range or query"})
			}
			job.Done = res.Page.Capped || next == "" || next == job.Next
			job.Next, job.Failed = next, false
		}
		state.Jobs[res.Key] = job
	}
	sort.SliceStable(out.Failures, func(i, j int) bool { return out.Failures[i].Provider < out.Failures[j].Provider })

	works := make([]domain.Work, len(state.Pending))
	for i, hit := range state.Pending {
		works[i] = hit.Work
	}
	merged, groups := domain.MergeWorkGroups(works)
	order := rankGroups(in.Sort, merged, groups, state.Pending)
	emitted := make([]bool, len(merged))
	for _, index := range order[:min(in.Limit, len(order))] {
		emitted[index] = true
		out.Works = append(out.Works, merged[index])
		if id := searchIdentity(merged[index]); id != "" {
			state.Seen = append(state.Seen, id)
		}
	}
	// Bound the interactive dedupe window; durable scans use research_*.
	const maxSeen = 10000
	if len(state.Seen) > maxSeen {
		state.Seen = state.Seen[len(state.Seen)-maxSeen:]
	}
	pending := state.Pending[:0]
	for i, hit := range state.Pending {
		if !emitted[groups[i]] {
			pending = append(pending, hit)
		}
	}
	state.Pending = pending
	return out
}

// rankGroups uses reciprocal rank fusion: a provider votes once per work,
// even when multiple ISSN scopes or duplicate records contain that work.
func rankGroups(mode string, works []domain.Work, groups []int, hits []searchHit) []int {
	order := make([]int, len(works))
	for i := range order {
		order[i] = i
	}
	type vote struct {
		group    int
		provider domain.Provider
	}
	best := make(map[vote]int)
	scores := make([]float64, len(works))
	for i, hit := range hits {
		v := vote{groups[i], hit.Provider}
		if old := best[v]; old == 0 || hit.Rank < old {
			if old != 0 {
				scores[v.group] -= 1 / float64(60+old)
			}
			best[v] = hit.Rank
			scores[v.group] += 1 / float64(60+hit.Rank)
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if mode == sortYear && works[a].Year != works[b].Year {
			return works[a].Year > works[b].Year
		}
		if mode == sortCitations && works[a].CitationCount != works[b].CitationCount {
			return works[a].CitationCount > works[b].CitationCount
		}
		return scores[a] > scores[b]
	})
	return order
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
