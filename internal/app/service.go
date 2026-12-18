// Package app implements application use-cases over providers, venues, and downloads.
package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/config"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/storage"
	"academic-search/internal/venue"
)

const (
	defaultSearchLimit = 25
	maxSearchLimit     = 100
	defaultCacheTTL    = 24 * time.Hour
	cacheProviderKey   = "app"

	sortRelevance = "relevance"
	sortYear      = "year"
	sortCitations = "citations"
)

// ProviderFailure is a sanitized partial-failure record for one upstream operation.
type ProviderFailure struct {
	Provider  domain.Provider `json:"provider"`
	Operation string          `json:"operation"`
	Code      apperr.Code     `json:"code"`
	Message   string          `json:"message"`
}

// SearchInput is the application-level paper search request.
type SearchInput struct {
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

// CoverageNote warns about known limitations of the selected journal's indexes.
type CoverageNote struct {
	VenueID  string `json:"venue_id"`
	Message  string `json:"message"`
	Homepage string `json:"homepage,omitempty"`
}

// SearchOutput is a merged search page plus optional partial failures.
type SearchOutput struct {
	CoverageNotes []CoverageNote    `json:"coverage_notes,omitempty"`
	Works         []domain.Work     `json:"works"`
	Failures      []ProviderFailure `json:"failures,omitempty"`
	NextCursor    string            `json:"next_cursor,omitempty"`
}

// Identifier selects exactly one paper identity for detail lookup.
type Identifier struct {
	DOI        string
	OpenAlexID string
	IEEEID     string
	ArXivID    string
	InternalID string
}

// FullTextOutput is ranked full-text candidates plus optional partial failures.
type FullTextOutput struct {
	WorkID     string                     `json:"work_id"`
	Candidates []domain.FullTextCandidate `json:"candidates"`
	Failures   []ProviderFailure          `json:"failures,omitempty"`
}

// ProviderStatus describes configuration health for one provider.
type ProviderStatus struct {
	Provider           domain.Provider `json:"provider"`
	Enabled            bool            `json:"enabled"`
	Experimental       bool            `json:"experimental"`
	MissingCredentials []string        `json:"missing_credentials,omitempty"`
	Message            string          `json:"message,omitempty"`
}

// WorkIDGetter resolves a provider's native work identifier.
type WorkIDGetter interface {
	GetByID(context.Context, string) (domain.Work, error)
}

// IEEEGetter resolves IEEE article IDs.
type IEEEGetter interface {
	GetByArticleID(context.Context, string) (domain.Work, error)
}

// ArXivGetter resolves arXiv IDs.
type ArXivGetter interface {
	GetByArXivID(context.Context, string) (domain.Work, error)
}

// Cache is an optional byte cache for successful search pages.
type Cache interface {
	GetCache(context.Context, string) ([]byte, bool, error)
	PutCache(context.Context, string, domain.Provider, []byte, time.Duration) error
}

// PDFResolver checks an upstream link or article landing page anonymously.
type PDFResolver interface {
	ResolvePublicPDF(context.Context, string, domain.FullTextCandidate) (domain.FullTextCandidate, error)
}

// Downloader fetches a full-text candidate into a download record.
type Downloader interface {
	Download(context.Context, string, domain.FullTextCandidate, string, access.Credentials) (domain.DownloadRecord, error)
}

// ResearchStore persists durable research runs.
type ResearchStore interface {
	PutResearchRun(context.Context, storage.ResearchRun) error
	GetResearchRun(context.Context, string) (storage.ResearchRun, bool, error)
	GetResearchRunByIdempotency(context.Context, string) (storage.ResearchRun, bool, error)
	ListResearchJobs(context.Context, string) ([]storage.ResearchJob, error)
	ReplaceResearchJobs(context.Context, string, []storage.ResearchJob) error
	PutResearchJob(context.Context, storage.ResearchJob) error
	PutResearchStep(context.Context, string, string, storage.ResearchStepResult) error
	GetResearchStep(context.Context, string, string) (storage.ResearchStepResult, bool, error)
	IngestResearchWorks(context.Context, string, string, domain.Provider, []domain.Work) (int, int, error)
	ListResearchWorks(context.Context, string, string, int, int) ([]domain.Work, int, error)
}

// Options configures the application service.
type Options struct {
	Venues          *venue.Registry
	Searchers       []provider.Searcher
	DOIResolvers    []provider.Detailer
	FullTextFinders []provider.FullTextFinder
	OpenAlex        WorkIDGetter
	DOAJ            WorkIDGetter
	IEEE            IEEEGetter
	ArXiv           ArXivGetter
	Cache           Cache
	CacheTTL        time.Duration
	Downloader      Downloader
	PDFResolver     PDFResolver
	Credentials     access.Credentials
	Statuses        []ProviderStatus
	Executor        *provider.Executor
	Research        ResearchStore
	ResearchConfig  config.ResearchConfig
}

// Service orchestrates multi-provider scholarly use-cases.
type Service struct {
	venues          *venue.Registry
	searchers       map[domain.Provider]provider.Searcher
	searcherOrder   []domain.Provider
	doiResolvers    []provider.Detailer
	fullTextFinders []provider.FullTextFinder
	openAlex        WorkIDGetter
	doaj            WorkIDGetter
	ieee            IEEEGetter
	arXiv           ArXivGetter
	cache           Cache
	cacheTTL        time.Duration
	cursors         searchCursors
	downloader      Downloader
	pdfResolver     PDFResolver
	credentials     access.Credentials
	statuses        []ProviderStatus
	executor        *provider.Executor
	research        ResearchStore
	researchCfg     config.ResearchConfig
	candidateMu     sync.Mutex
	candidates      map[string]candidateEntry
	candidateTTL    time.Duration
	maxCandidates   int
}

// New validates options and returns a ready Service.
func New(opts Options) (*Service, error) {
	if opts.Venues == nil {
		return nil, apperr.New(apperr.CodeInvalidArgument, "venues registry is required")
	}
	if len(opts.Searchers) == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "at least one searcher is required")
	}
	if opts.Downloader == nil {
		return nil, apperr.New(apperr.CodeInvalidArgument, "downloader is required")
	}

	searchers := make(map[domain.Provider]provider.Searcher, len(opts.Searchers))
	order := make([]domain.Provider, 0, len(opts.Searchers))
	for _, s := range opts.Searchers {
		if s == nil {
			return nil, apperr.New(apperr.CodeInvalidArgument, "searcher must not be nil")
		}
		name := s.Name()
		if _, exists := searchers[name]; exists {
			return nil, apperr.New(apperr.CodeInvalidArgument, fmt.Sprintf("duplicate searcher %q", name))
		}
		searchers[name] = s
		order = append(order, name)
	}

	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	researchCfg := opts.ResearchConfig
	if researchCfg.MaxConcurrency < 1 {
		researchCfg.MaxConcurrency = 6
	}
	if researchCfg.MaxRequestsPerStep < 1 {
		researchCfg.MaxRequestsPerStep = 32
	}
	if researchCfg.StepTimeout <= 0 {
		researchCfg.StepTimeout = time.Minute
	}
	if researchCfg.MaxRecordsPerRun < 1 {
		researchCfg.MaxRecordsPerRun = 100000
	}
	if researchCfg.MaxQueryVariants < 1 {
		researchCfg.MaxQueryVariants = 12
	}
	if researchCfg.Retention <= 0 {
		researchCfg.Retention = 720 * time.Hour
	}

	resolvers := make([]provider.Detailer, 0, len(opts.DOIResolvers))
	for _, r := range opts.DOIResolvers {
		if r == nil {
			return nil, apperr.New(apperr.CodeInvalidArgument, "doi resolver must not be nil")
		}
		resolvers = append(resolvers, r)
	}

	finders := make([]provider.FullTextFinder, 0, len(opts.FullTextFinders))
	for _, f := range opts.FullTextFinders {
		if f == nil {
			return nil, apperr.New(apperr.CodeInvalidArgument, "fulltext finder must not be nil")
		}
		finders = append(finders, f)
	}

	return &Service{
		venues:          opts.Venues,
		searchers:       searchers,
		searcherOrder:   order,
		doiResolvers:    resolvers,
		fullTextFinders: finders,
		openAlex:        opts.OpenAlex,
		doaj:            opts.DOAJ,
		ieee:            opts.IEEE,
		arXiv:           opts.ArXiv,
		cache:           opts.Cache,
		cacheTTL:        ttl,
		downloader:      opts.Downloader,
		pdfResolver:     opts.PDFResolver,
		credentials:     cloneCredentials(opts.Credentials),
		statuses:        cloneStatuses(opts.Statuses),
		executor:        opts.Executor,
		research:        opts.Research,
		researchCfg:     researchCfg,
		candidates:      make(map[string]candidateEntry),
		candidateTTL:    30 * time.Minute,
		maxCandidates:   4096,
	}, nil
}

// ListVenues returns the matching catalog entries, or all journals for an empty query.
func (s *Service) ListVenues(query string) []domain.Venue {
	if s == nil || s.venues == nil {
		return nil
	}
	return s.venues.Find(query)
}

// Status returns defensive copies of configured provider statuses in stable order.
func (s *Service) Status() []ProviderStatus {
	if s == nil {
		return nil
	}
	out := cloneStatuses(s.statuses)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func cloneCredentials(in access.Credentials) access.Credentials {
	if in == nil {
		return nil
	}
	out := make(access.Credentials, len(in))
	for provider, byAuth := range in {
		if byAuth == nil {
			out[provider] = nil
			continue
		}
		inner := make(map[domain.AuthRequirement]bool, len(byAuth))
		for k, v := range byAuth {
			inner[k] = v
		}
		out[provider] = inner
	}
	return out
}

func cloneStatuses(in []ProviderStatus) []ProviderStatus {
	if in == nil {
		return nil
	}
	out := make([]ProviderStatus, len(in))
	for i, st := range in {
		out[i] = ProviderStatus{
			Provider:     st.Provider,
			Enabled:      st.Enabled,
			Experimental: st.Experimental,
			Message:      st.Message,
		}
		if st.MissingCredentials != nil {
			out[i].MissingCredentials = append([]string(nil), st.MissingCredentials...)
		}
	}
	return out
}

func cloneSearchOutput(in SearchOutput) SearchOutput {
	out := SearchOutput{NextCursor: in.NextCursor, CoverageNotes: append([]CoverageNote(nil), in.CoverageNotes...)}
	if in.Works != nil {
		out.Works = make([]domain.Work, len(in.Works))
		for i := range in.Works {
			out.Works[i] = domain.MergeWork(in.Works[i], domain.Work{})
		}
	}
	if in.Failures != nil {
		out.Failures = append([]ProviderFailure(nil), in.Failures...)
	}
	return out
}

func cloneWork(w domain.Work) domain.Work {
	return domain.MergeWork(w, domain.Work{})
}

func cloneCandidates(in []domain.FullTextCandidate) []domain.FullTextCandidate {
	if in == nil {
		return nil
	}
	out := make([]domain.FullTextCandidate, len(in))
	copy(out, in)
	return out
}

func providerFailure(p domain.Provider, operation string, err error, generic string) ProviderFailure {
	code := apperr.CodeInternal
	if err != nil {
		code = apperr.CodeOf(err)
	}
	msg := strings.TrimSpace(generic)
	switch code {
	case apperr.CodeAnonymousSearchPaused:
		msg = "OpenAlex temporarily paused anonymous search; retry later or configure OPENALEX_API_KEY"
	case apperr.CodeUnsupportedFilter:
		msg = "source cannot apply the requested filter"
	}
	if msg == "" {
		msg = "provider operation failed"
	}
	return ProviderFailure{
		Provider:  p,
		Operation: operation,
		Code:      code,
		Message:   msg,
	}
}

func nonEmpty(ss ...string) bool {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}
