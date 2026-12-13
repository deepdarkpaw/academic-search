package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/storage"
)

const researchPlannerVersion = "research-v3"

const (
	researchStateCreated   = "created"
	researchStateRunning   = "running"
	researchStatePaused    = "paused"
	researchStateExhausted = "exhausted"
	researchStatePartial   = "partial"
	researchStateBlocked   = "blocked"
	researchStateFailed    = "failed"

	jobStatePlanned         = "planned"
	jobStateRunning         = "running"
	jobStateExhausted       = "exhausted"
	jobStateCapped          = "capped"
	jobStateBudgetExhausted = "budget_exhausted"
	jobStateQuotaLimited    = "quota_limited"
	jobStateAuthRequired    = "auth_required"
	jobStateFailed          = "failed"
)

// ResearchStartInput creates a durable research run.
type ResearchStartInput struct {
	Query          string
	QueryVariants  []string
	Venues         []string
	Authors        []string
	FromYear       int
	ToYear         int
	OpenAccessOnly bool
	Sources        []domain.Provider
	Sort           string
	IdempotencyKey string
	MaxRequests    int
	TimeBudget     time.Duration
	MaxRecords     int
}

// ResearchContinueInput advances an existing run.
type ResearchContinueInput struct {
	RunID       string
	StepID      string
	MaxRequests int
	TimeBudget  time.Duration
}

// ResearchCoverage is one job's observed state.
type ResearchCoverage struct {
	JobID        string          `json:"job_id"`
	Provider     domain.Provider `json:"provider"`
	QueryVariant string          `json:"query_variant"`
	Partition    string          `json:"partition,omitempty"`
	VenueISSNs   []string        `json:"venue_issns,omitempty"`
	State        string          `json:"state"`
	Scanned      int             `json:"scanned"`
	Accepted     int             `json:"accepted"`
	Total        int64           `json:"total,omitempty"`
	LastError    string          `json:"last_error,omitempty"`
}

// ResearchStepOutput is returned by start/continue.
type ResearchStepOutput struct {
	CoverageNotes []CoverageNote     `json:"coverage_notes,omitempty"`
	RunID         string             `json:"run_id"`
	State         string             `json:"state"`
	CanContinue   bool               `json:"can_continue"`
	Requests      int                `json:"requests"`
	Scanned       int                `json:"scanned"`
	Accepted      int                `json:"accepted"`
	UniqueWorks   int                `json:"unique_works"`
	Coverage      []ResearchCoverage `json:"coverage"`
	Failures      []ProviderFailure  `json:"failures,omitempty"`
	Termination   string             `json:"termination,omitempty"`
}

// ResearchStatusOutput is a read-only run snapshot.
type ResearchStatusOutput struct {
	CoverageNotes []CoverageNote     `json:"coverage_notes,omitempty"`
	RunID         string             `json:"run_id"`
	State         string             `json:"state"`
	CanContinue   bool               `json:"can_continue"`
	Query         string             `json:"query"`
	Variants      []string           `json:"query_variants,omitempty"`
	Sources       []domain.Provider  `json:"sources"`
	Scanned       int                `json:"scanned"`
	Accepted      int                `json:"accepted"`
	UniqueWorks   int                `json:"unique_works"`
	Coverage      []ResearchCoverage `json:"coverage"`
	LastError     string             `json:"last_error,omitempty"`
}

// ResearchResultsOutput pages persisted unique works.
type ResearchResultsOutput struct {
	Works      []domain.Work `json:"works"`
	Total      int           `json:"total"`
	NextOffset int           `json:"next_offset,omitempty"`
}

type researchRequest struct {
	CoverageNotes  []CoverageNote    `json:"coverage_notes,omitempty"`
	Query          string            `json:"query"`
	QueryVariants  []string          `json:"query_variants"`
	Venues         []string          `json:"venues"`
	Authors        []string          `json:"authors"`
	FromYear       int               `json:"from_year"`
	ToYear         int               `json:"to_year"`
	OpenAccessOnly bool              `json:"open_access_only"`
	Sources        []domain.Provider `json:"sources"`
	Sort           string            `json:"sort"`
	MaxRecords     int               `json:"max_records"`
}

// StartResearch creates or resumes an idempotent research run and executes one bounded step.
func (s *Service) StartResearch(ctx context.Context, in ResearchStartInput) (ResearchStepOutput, error) {
	if s == nil || s.research == nil {
		return ResearchStepOutput{}, apperr.New(apperr.CodeProviderUnavailable, "research store is not configured")
	}
	req, err := s.normalizeResearchRequest(in)
	if err != nil {
		return ResearchStepOutput{}, err
	}
	if key := strings.TrimSpace(in.IdempotencyKey); key != "" {
		if existing, ok, gerr := s.research.GetResearchRunByIdempotency(ctx, key); gerr != nil {
			return ResearchStepOutput{}, gerr
		} else if ok {
			return s.ContinueResearch(ctx, ResearchContinueInput{RunID: existing.ID, StepID: "start", MaxRequests: in.MaxRequests, TimeBudget: in.TimeBudget})
		}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return ResearchStepOutput{}, apperr.Wrap(apperr.CodeInternal, "encode research request", err)
	}
	sum := sha256.Sum256(raw)
	now := time.Now().UTC()
	run := storage.ResearchRun{
		ID:             newResearchID("run"),
		IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
		RequestJSON:    raw,
		RequestHash:    hex.EncodeToString(sum[:]),
		PlannerVersion: researchPlannerVersion,
		State:          researchStateCreated,
		Sort:           req.Sort,
		MaxRecords:     req.MaxRecords,
		ExpiresAt:      now.Add(s.researchCfg.Retention),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	jobs, err := s.planResearchJobs(req, run.ID)
	if err != nil {
		return ResearchStepOutput{}, err
	}
	if err := s.research.PutResearchRun(ctx, run); err != nil {
		return ResearchStepOutput{}, err
	}
	if err := s.research.ReplaceResearchJobs(ctx, run.ID, jobs); err != nil {
		return ResearchStepOutput{}, err
	}
	return s.ContinueResearch(ctx, ResearchContinueInput{RunID: run.ID, StepID: "start", MaxRequests: in.MaxRequests, TimeBudget: in.TimeBudget})
}

// ContinueResearch advances a run by at most the requested number of provider calls.
func (s *Service) ContinueResearch(ctx context.Context, in ResearchContinueInput) (ResearchStepOutput, error) {
	if s == nil || s.research == nil {
		return ResearchStepOutput{}, apperr.New(apperr.CodeProviderUnavailable, "research store is not configured")
	}
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		return ResearchStepOutput{}, apperr.New(apperr.CodeInvalidArgument, "run_id is required")
	}
	stepID := strings.TrimSpace(in.StepID)
	if stepID == "" {
		stepID = newResearchID("step")
	}
	if cached, ok, err := s.research.GetResearchStep(ctx, runID, stepID); err != nil {
		return ResearchStepOutput{}, err
	} else if ok {
		var out ResearchStepOutput
		if err := json.Unmarshal(cached.ResultJSON, &out); err != nil {
			return ResearchStepOutput{}, apperr.Wrap(apperr.CodeStorage, "decode cached research step", err)
		}
		return out, nil
	}

	run, ok, err := s.research.GetResearchRun(ctx, runID)
	if err != nil {
		return ResearchStepOutput{}, err
	}
	if !ok {
		return ResearchStepOutput{}, apperr.New(apperr.CodeNotFound, "research run not found")
	}
	if run.PlannerVersion != researchPlannerVersion {
		return ResearchStepOutput{}, apperr.New(apperr.CodeCursorResetRequired, "research routing changed; start a new run")
	}
	var req researchRequest
	if err := json.Unmarshal(run.RequestJSON, &req); err != nil {
		return ResearchStepOutput{}, apperr.Wrap(apperr.CodeStorage, "decode research request", err)
	}
	jobs, err := s.research.ListResearchJobs(ctx, runID)
	if err != nil {
		return ResearchStepOutput{}, err
	}

	budget := in.MaxRequests
	if budget <= 0 {
		budget = s.researchCfg.MaxRequestsPerStep
	}
	timeout := in.TimeBudget
	if timeout <= 0 {
		timeout = s.researchCfg.StepTimeout
	}
	stepCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out := ResearchStepOutput{RunID: runID, CoverageNotes: req.CoverageNotes}
	failures := make([]ProviderFailure, 0)
	requests := 0
	for requests < budget {
		idx := nextOpenResearchJob(jobs)
		if idx < 0 {
			break
		}
		if run.UniqueWorks >= run.MaxRecords {
			jobs[idx].State = jobStateBudgetExhausted
			jobs[idx].UpdatedAt = time.Now().UTC()
			_ = s.research.PutResearchJob(stepCtx, jobs[idx])
			continue
		}
		job := jobs[idx]
		searcher, ok := s.searchers[job.Provider]
		if !ok {
			jobs[idx].State = jobStateFailed
			jobs[idx].LastError = "provider is not configured"
			jobs[idx].UpdatedAt = time.Now().UTC()
			_ = s.research.PutResearchJob(stepCtx, jobs[idx])
			failures = append(failures, ProviderFailure{Provider: job.Provider, Operation: "research", Code: apperr.CodeProviderUnavailable, Message: "provider is not configured"})
			continue
		}
		page, searchErr := s.searchResearchJob(stepCtx, searcher, req, job)
		requests++
		out.Requests++
		if searchErr != nil {
			jobs[idx] = applyResearchJobError(job, searchErr)
			failures = append(failures, providerFailure(job.Provider, "research", searchErr, "provider search failed"))
			_ = s.research.PutResearchJob(stepCtx, jobs[idx])
			if stepCtx.Err() != nil {
				break
			}
			continue
		}
		scanned := page.Scanned
		if scanned == 0 {
			scanned = len(page.Works)
		}
		accepted, uniqueDelta, ierr := s.research.IngestResearchWorks(stepCtx, runID, job.ID, job.Provider, page.Works)
		if ierr != nil {
			return ResearchStepOutput{}, ierr
		}
		jobs[idx].Scanned += scanned
		jobs[idx].Accepted += accepted
		if page.Total > 0 {
			jobs[idx].Total = page.Total
		}
		jobs[idx].InputCursor = job.NextCursor
		jobs[idx].NextCursor = strings.TrimSpace(page.NextCursor)
		jobs[idx].State = jobStateRunning
		if page.Capped {
			jobs[idx].State = jobStateCapped
		} else if jobs[idx].NextCursor == "" {
			jobs[idx].State = jobStateExhausted
		} else if cap := provider.KnownCapability(job.Provider); cap.MaxWindow > 0 && int64(jobs[idx].Scanned) >= cap.MaxWindow {
			jobs[idx].State = jobStateCapped
		}
		jobs[idx].UpdatedAt = time.Now().UTC()
		run.Scanned += scanned
		run.Accepted += accepted
		run.UniqueWorks += uniqueDelta
		out.Scanned += scanned
		out.Accepted += accepted
		if err := s.research.PutResearchJob(stepCtx, jobs[idx]); err != nil {
			return ResearchStepOutput{}, err
		}
		if stepCtx.Err() != nil {
			break
		}
	}

	run.State = aggregateResearchState(jobs, run)
	run.UpdatedAt = time.Now().UTC()
	if err := s.research.PutResearchRun(ctx, run); err != nil {
		return ResearchStepOutput{}, err
	}
	out.State = run.State
	out.UniqueWorks = run.UniqueWorks
	out.Coverage = coverageFromJobs(jobs)
	out.Failures = failures
	out.CanContinue = researchCanContinue(jobs, run)
	if !out.CanContinue {
		out.Termination = run.State
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return ResearchStepOutput{}, apperr.Wrap(apperr.CodeInternal, "encode research step", err)
	}
	if err := s.research.PutResearchStep(ctx, runID, stepID, storage.ResearchStepResult{
		Requests: out.Requests, Scanned: out.Scanned, Accepted: out.Accepted, UniqueWorks: out.UniqueWorks, ResultJSON: raw,
	}); err != nil {
		return ResearchStepOutput{}, err
	}
	return out, nil
}

// ResearchStatus returns a read-only coverage snapshot.
func (s *Service) ResearchStatus(ctx context.Context, runID string) (ResearchStatusOutput, error) {
	if s == nil || s.research == nil {
		return ResearchStatusOutput{}, apperr.New(apperr.CodeProviderUnavailable, "research store is not configured")
	}
	run, ok, err := s.research.GetResearchRun(ctx, strings.TrimSpace(runID))
	if err != nil {
		return ResearchStatusOutput{}, err
	}
	if !ok {
		return ResearchStatusOutput{}, apperr.New(apperr.CodeNotFound, "research run not found")
	}
	var req researchRequest
	if err := json.Unmarshal(run.RequestJSON, &req); err != nil {
		return ResearchStatusOutput{}, apperr.Wrap(apperr.CodeStorage, "decode research request", err)
	}
	jobs, err := s.research.ListResearchJobs(ctx, run.ID)
	if err != nil {
		return ResearchStatusOutput{}, err
	}
	return ResearchStatusOutput{
		CoverageNotes: req.CoverageNotes,
		RunID:         run.ID,
		State:         run.State,
		CanContinue:   researchCanContinue(jobs, run),
		Query:         req.Query,
		Variants:      req.QueryVariants,
		Sources:       req.Sources,
		Scanned:       run.Scanned,
		Accepted:      run.Accepted,
		UniqueWorks:   run.UniqueWorks,
		Coverage:      coverageFromJobs(jobs),
		LastError:     run.LastError,
	}, nil
}

// ResearchResults pages unique works from a completed or in-progress run.
func (s *Service) ResearchResults(ctx context.Context, runID, sortMode string, offset, limit int) (ResearchResultsOutput, error) {
	if s == nil || s.research == nil {
		return ResearchResultsOutput{}, apperr.New(apperr.CodeProviderUnavailable, "research store is not configured")
	}
	run, ok, err := s.research.GetResearchRun(ctx, strings.TrimSpace(runID))
	if err != nil {
		return ResearchResultsOutput{}, err
	}
	if !ok {
		return ResearchResultsOutput{}, apperr.New(apperr.CodeNotFound, "research run not found")
	}
	if sortMode == "" {
		sortMode = run.Sort
	}
	works, total, err := s.research.ListResearchWorks(ctx, run.ID, sortMode, offset, limit)
	if err != nil {
		return ResearchResultsOutput{}, err
	}
	s.registerSearchCandidates(works)
	out := ResearchResultsOutput{Works: works, Total: total}
	if offset+len(works) < total {
		out.NextOffset = offset + len(works)
	}
	return out, nil
}

func (s *Service) normalizeResearchRequest(in ResearchStartInput) (researchRequest, error) {
	normalized, journals, err := s.normalizeSearchInput(SearchInput{
		Query: in.Query, Venues: in.Venues, Authors: in.Authors,
		FromYear: in.FromYear, ToYear: in.ToYear, OpenAccessOnly: in.OpenAccessOnly,
		Sources: in.Sources, Sort: in.Sort, Limit: defaultSearchLimit,
	})
	if err != nil {
		return researchRequest{}, err
	}
	variants := compactStrings(append([]string{normalized.Query}, in.QueryVariants...))
	if len(variants) == 0 {
		// normalizeSearchInput already accepted a venue-only or author-only query.
		variants = []string{""}
	}
	if len(variants) > s.researchCfg.MaxQueryVariants {
		variants = variants[:s.researchCfg.MaxQueryVariants]
	}
	maxRecords := in.MaxRecords
	if maxRecords <= 0 || maxRecords > s.researchCfg.MaxRecordsPerRun {
		maxRecords = s.researchCfg.MaxRecordsPerRun
	}
	return researchRequest{
		CoverageNotes:  coverageNotes(journals),
		Query:          normalized.Query,
		QueryVariants:  variants,
		Venues:         normalized.Venues,
		Authors:        normalized.Authors,
		FromYear:       normalized.FromYear,
		ToYear:         normalized.ToYear,
		OpenAccessOnly: normalized.OpenAccessOnly,
		Sources:        normalized.Sources,
		Sort:           normalized.Sort,
		MaxRecords:     maxRecords,
	}, nil
}

func (s *Service) planResearchJobs(req researchRequest, runID string) ([]storage.ResearchJob, error) {
	resolved, err := s.resolveSearchVenues(req.Venues)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	jobs := make([]storage.ResearchJob, 0)
	for _, source := range req.Sources {
		if _, ok := s.searchers[source]; !ok {
			continue
		}
		for _, scope := range venueSearchScopes(source, resolved) {
			// Year-by-year windows multiply by source, ISSN, and query variant.
			// Bound the plan before allocating the next partition batch.
			partitions := 1
			capability := provider.KnownCapability(source)
			if req.FromYear > 0 && req.ToYear > 0 && capability.MaxWindow > 0 && capability.DatePrecision != provider.DateNone {
				partitions = req.ToYear - req.FromYear + 1
			}
			if len(jobs)+len(req.QueryVariants)*partitions > 4096 {
				return nil, apperr.New(apperr.CodeCapped, "too many search partitions; narrow the year range or select fewer journals")
			}
			jobs = append(jobs, planScopedResearchJobs(req, runID, source, scope, now)...)
		}
	}
	if len(jobs) == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "no research jobs could be planned")
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].ID < jobs[j].ID })
	return jobs, nil
}

func planScopedResearchJobs(req researchRequest, runID string, source domain.Provider, scope venueScope, now time.Time) []storage.ResearchJob {
	partitions := planPartitions(req.FromYear, req.ToYear, provider.KnownCapability(source))
	jobs := make([]storage.ResearchJob, 0, len(req.QueryVariants)*len(partitions))
	for _, variant := range req.QueryVariants {
		if strings.TrimSpace(variant) == "" && len(req.Venues) == 0 && len(req.Authors) == 0 {
			continue
		}
		for _, part := range partitions {
			jobs = append(jobs, storage.ResearchJob{
				ID:           researchJobID(runID, source, variant, part.key+"|"+scope.key),
				RunID:        runID,
				Provider:     source,
				QueryVariant: variant,
				PartitionKey: part.key,
				VenueISSNs:   append([]string(nil), scope.issns...),
				FromYear:     part.from,
				ToYear:       part.to,
				State:        jobStatePlanned,
				UpdatedAt:    now,
			})
		}
	}
	return jobs
}

type yearPartition struct {
	key  string
	from int
	to   int
}

func planPartitions(from, to int, capab provider.Capability) []yearPartition {
	if from <= 0 && to <= 0 {
		return []yearPartition{{key: "all", from: 0, to: 0}}
	}
	// A missing bound is not a request for exactly one year. Partition only
	// fully specified ranges; otherwise let the provider apply the open bound.
	if from <= 0 || to <= 0 || capab.MaxWindow <= 0 || capab.DatePrecision == provider.DateNone {
		return []yearPartition{{key: fmt.Sprintf("%d-%d", from, to), from: from, to: to}}
	}
	out := make([]yearPartition, 0, to-from+1)
	for year := from; year <= to; year++ {
		out = append(out, yearPartition{key: strconv.Itoa(year), from: year, to: year})
	}
	if len(out) == 0 {
		return []yearPartition{{key: "all", from: from, to: to}}
	}
	return out
}

func (s *Service) searchResearchJob(ctx context.Context, searcher provider.Searcher, req researchRequest, job storage.ResearchJob) (provider.SearchPage, error) {
	limit := provider.KnownCapability(job.Provider).ClampPageSize(100)
	searchReq := provider.SearchRequest{
		Query:          job.QueryVariant,
		VenueISSNs:     append([]string(nil), job.VenueISSNs...),
		Authors:        append([]string(nil), req.Authors...),
		FromYear:       job.FromYear,
		ToYear:         job.ToYear,
		OpenAccessOnly: req.OpenAccessOnly,
		Sort:           req.Sort,
		Limit:          limit,
		Cursor:         job.NextCursor,
	}
	var page provider.SearchPage
	err := func() error {
		run := func(ctx context.Context) error {
			var serr error
			page, serr = searcher.Search(ctx, searchReq)
			return serr
		}
		if s.executor != nil {
			return s.executor.Run(ctx, job.Provider, run)
		}
		return run(ctx)
	}()
	for i := range page.Works {
		s.resolveWorkVenue(&page.Works[i])
	}
	return page, err
}

func nextOpenResearchJob(jobs []storage.ResearchJob) int {
	// Give each journal/source/variant a first page before following deep
	// cursor chains; persistent timestamps keep this fair across steps.
	oldest := -1
	for i, job := range jobs {
		switch job.State {
		case jobStatePlanned, "":
			return i
		case jobStateRunning:
			if oldest < 0 || job.UpdatedAt.Before(jobs[oldest].UpdatedAt) {
				oldest = i
			}
		}
	}
	return oldest
}

func applyResearchJobError(job storage.ResearchJob, err error) storage.ResearchJob {
	job.RetryCount++
	job.UpdatedAt = time.Now().UTC()
	job.LastError = providerFailure(job.Provider, "research", err, "provider search failed").Message
	switch apperr.CodeOf(err) {
	case apperr.CodeAuthRequired:
		job.State = jobStateAuthRequired
	case apperr.CodeQuotaLimited, apperr.CodeRateLimited:
		job.State = jobStateQuotaLimited
	case apperr.CodeCapped:
		job.State = jobStateCapped
	default:
		job.State = jobStateFailed
	}
	return job
}

func aggregateResearchState(jobs []storage.ResearchJob, run storage.ResearchRun) string {
	if len(jobs) == 0 {
		return researchStateFailed
	}
	open, failed, blocked, capped := 0, 0, 0, 0
	for _, job := range jobs {
		switch job.State {
		case jobStatePlanned, jobStateRunning, "":
			open++
		case jobStateFailed:
			failed++
		case jobStateAuthRequired, jobStateQuotaLimited, jobStateBudgetExhausted:
			blocked++
		case jobStateCapped:
			capped++
		}
	}
	if open > 0 {
		return researchStateRunning
	}
	if blocked > 0 {
		return researchStateBlocked
	}
	if failed > 0 && failed == len(jobs) {
		return researchStateFailed
	}
	if failed > 0 || capped > 0 {
		return researchStatePartial
	}
	if run.UniqueWorks >= run.MaxRecords && run.MaxRecords > 0 {
		return researchStatePartial
	}
	return researchStateExhausted
}

func researchCanContinue(jobs []storage.ResearchJob, run storage.ResearchRun) bool {
	if run.UniqueWorks >= run.MaxRecords && run.MaxRecords > 0 {
		return false
	}
	return nextOpenResearchJob(jobs) >= 0
}

func coverageFromJobs(jobs []storage.ResearchJob) []ResearchCoverage {
	out := make([]ResearchCoverage, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, ResearchCoverage{
			JobID: job.ID, Provider: job.Provider, QueryVariant: job.QueryVariant,
			Partition: job.PartitionKey, VenueISSNs: append([]string(nil), job.VenueISSNs...), State: job.State, Scanned: job.Scanned,
			Accepted: job.Accepted, Total: job.Total, LastError: job.LastError,
		})
	}
	return out
}

func researchJobID(runID string, source domain.Provider, variant, partition string) string {
	sum := sha256.Sum256([]byte(runID + "|" + string(source) + "|" + variant + "|" + partition))
	return hex.EncodeToString(sum[:12])
}

func newResearchID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:]) + strconv.FormatInt(time.Now().UTC().UnixNano(), 36)
}
