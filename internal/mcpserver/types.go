package mcpserver

import (
	"sort"
	"strings"

	"academic-search/internal/app"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// ToolError is a sanitized tool-level failure returned in structured output.
type ToolError struct {
	Code    apperr.Code `json:"code"`
	Message string      `json:"message"`
}

// ToolResult is the stable structured envelope for MCP tool responses.
type ToolResult[T any] struct {
	Data  *T         `json:"data,omitempty"`
	Error *ToolError `json:"error,omitempty"`
}

// SearchPapersInput is the MCP input schema for search_papers.
type SearchPapersInput struct {
	Query          string            `json:"query,omitempty"`
	Venues         []string          `json:"venues,omitempty"`
	Authors        []string          `json:"authors,omitempty"`
	FromYear       int               `json:"from_year,omitempty"`
	ToYear         int               `json:"to_year,omitempty"`
	OpenAccessOnly bool              `json:"open_access_only,omitempty"`
	Sources        []domain.Provider `json:"sources,omitempty"`
	Sort           string            `json:"sort,omitempty"`
	Limit          int               `json:"limit,omitempty"`
	Cursor         string            `json:"cursor,omitempty"`
}

// Paper is the compact public MCP representation of a scholarly work.
//
// It deliberately omits internal merge and provenance fields such as
// provider_records, provenance, author given/family/orcid, original_id, and
// source_url. Internal domain.Work values remain unchanged for providers and merge.
type Paper struct {
	// ID is the internal work identifier. It is omitted when DOI is present.
	ID string `json:"id,omitempty"`
	// DOI is the paper DOI when known.
	DOI                string                     `json:"doi,omitempty"`
	Title              string                     `json:"title"`
	Authors            []string                   `json:"authors,omitempty"`
	Abstract           string                     `json:"abstract,omitempty"`
	Year               int                        `json:"year,omitempty"`
	VenueID            string                     `json:"venue_id,omitempty"`
	CitationCount      int64                      `json:"citation_count,omitempty"`
	ExternalIDs        map[domain.Provider]string `json:"external_ids,omitempty"`
	Sources            []domain.Provider          `json:"sources,omitempty"`
	SourceCredit       string                     `json:"source_credit,omitempty"`
	FullTextCandidates []domain.FullTextCandidate `json:"fulltext_candidates,omitempty"`
}

// SearchPapersOutput is the compact search tool payload.
// JSON keys works, failures, and next_cursor are preserved for clients.
type SearchPapersOutput struct {
	CoverageNotes []app.CoverageNote    `json:"coverage_notes,omitempty"`
	Works         []Paper               `json:"works"`
	Failures      []app.ProviderFailure `json:"failures,omitempty"`
	NextCursor    string                `json:"next_cursor,omitempty"`
}

// GetPaperInput is the MCP input schema for get_paper.
type GetPaperInput struct {
	DOI        string `json:"doi,omitempty"`
	OpenAlexID string `json:"openalex_id,omitempty"`
	IEEEID     string `json:"ieee_id,omitempty"`
	ArXivID    string `json:"arxiv_id,omitempty"`
	InternalID string `json:"internal_id,omitempty"`
}

// ListVenuesInput is the MCP input schema for list_venues.
type ListVenuesInput struct {
	Query string `json:"query,omitempty"`
}

// ListVenuesOutput is the MCP output payload for list_venues.
type ListVenuesOutput struct {
	Venues []domain.Venue `json:"venues"`
}

// PaperRef is a minimal public paper reference for find_fulltext.
// Only id and/or doi may be supplied; full domain.Work fields are not accepted.
type PaperRef struct {
	ID  string `json:"id,omitempty"`
	DOI string `json:"doi,omitempty"`
}

// FindFullTextInput is the MCP input schema for find_fulltext.
// Exactly one of Work or DOI must be provided.
type FindFullTextInput struct {
	Work   *PaperRef `json:"work,omitempty"`
	DOI    string    `json:"doi,omitempty"`
	Verify bool      `json:"verify,omitempty"`
}

// DownloadPDFInput is the MCP input schema for download_pdf.
type DownloadPDFInput struct {
	WorkID    string                    `json:"work_id"`
	Candidate *domain.FullTextCandidate `json:"candidate,omitempty"`
	Filename  string                    `json:"filename,omitempty"`
}

// ResearchStartInput is the MCP input schema for research_start.
type ResearchStartInput struct {
	Query          string            `json:"query,omitempty"`
	QueryVariants  []string          `json:"query_variants,omitempty"`
	Venues         []string          `json:"venues,omitempty"`
	Authors        []string          `json:"authors,omitempty"`
	FromYear       int               `json:"from_year,omitempty"`
	ToYear         int               `json:"to_year,omitempty"`
	OpenAccessOnly bool              `json:"open_access_only,omitempty"`
	Sources        []domain.Provider `json:"sources,omitempty"`
	Sort           string            `json:"sort,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	MaxRequests    int               `json:"max_requests,omitempty"`
	TimeBudgetMS   int               `json:"time_budget_ms,omitempty"`
	MaxRecords     int               `json:"max_records,omitempty"`
}

// ResearchContinueInput is the MCP input schema for research_continue.
type ResearchContinueInput struct {
	RunID        string `json:"run_id"`
	StepID       string `json:"step_id,omitempty"`
	MaxRequests  int    `json:"max_requests,omitempty"`
	TimeBudgetMS int    `json:"time_budget_ms,omitempty"`
}

// ResearchStatusInput is the MCP input schema for research_status.
type ResearchStatusInput struct {
	RunID string `json:"run_id"`
}

// ResearchResultsInput is the MCP input schema for research_results.
type ResearchResultsInput struct {
	RunID  string `json:"run_id"`
	Sort   string `json:"sort,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// ResearchResultsOutput is the compact research result page.
type ResearchResultsOutput struct {
	Works      []Paper `json:"works"`
	Total      int     `json:"total"`
	NextOffset int     `json:"next_offset,omitempty"`
}

// ServiceStatusInput is the MCP input schema for service_status.
type ServiceStatusInput struct{}

// ServiceStatusOutput is the MCP output payload for service_status.
type ServiceStatusOutput struct {
	Providers []app.ProviderStatus `json:"providers"`
}

// PaperFromWork converts an internal domain.Work into the compact public Paper DTO.
func PaperFromWork(w domain.Work) Paper {
	out := Paper{
		Title:         w.Title,
		Abstract:      w.Abstract,
		Year:          w.Year,
		VenueID:       w.VenueID,
		CitationCount: w.CitationCount,
	}

	doi, hasDOI := domain.NormalizeDOI(w.DOI)
	if hasDOI {
		out.DOI = doi
		// Public contract: omit id when a DOI is present.
	} else if id := strings.TrimSpace(w.ID); id != "" {
		out.ID = id
	}

	if authors := paperAuthors(w.Authors); len(authors) > 0 {
		out.Authors = authors
	}
	if ids := filterExternalIDs(w.ExternalIDs, doi, out.ID); len(ids) > 0 {
		out.ExternalIDs = ids
	}
	if sources := paperSources(w); len(sources) > 0 {
		out.Sources = sources
		for _, source := range sources {
			if source == domain.ProviderJStage {
				out.SourceCredit = "Provided by JST. Powered by J-STAGE: https://www.jstage.jst.go.jp/"
			}
		}
	}
	if len(w.FullTextCandidates) > 0 {
		out.FullTextCandidates = append([]domain.FullTextCandidate(nil), w.FullTextCandidates...)
	}
	return out
}

// SearchPapersOutputFromApp maps an application SearchOutput to the public MCP shape.
func SearchPapersOutputFromApp(in app.SearchOutput) SearchPapersOutput {
	works := make([]Paper, 0, len(in.Works))
	for _, w := range in.Works {
		works = append(works, PaperFromWork(w))
	}
	var failures []app.ProviderFailure
	if len(in.Failures) > 0 {
		failures = append([]app.ProviderFailure(nil), in.Failures...)
	}
	return SearchPapersOutput{
		CoverageNotes: in.CoverageNotes,
		Works:         works,
		Failures:      failures,
		NextCursor:    in.NextCursor,
	}
}

func paperAuthors(authors []domain.Author) []string {
	if len(authors) == 0 {
		return nil
	}
	out := make([]string, 0, len(authors))
	for _, a := range authors {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			given := strings.TrimSpace(a.Given)
			family := strings.TrimSpace(a.Family)
			switch {
			case given != "" && family != "":
				name = given + " " + family
			case family != "":
				name = family
			case given != "":
				name = given
			}
		}
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// filterExternalIDs drops empty values and IDs that only restate the canonical DOI.
func filterExternalIDs(ids map[domain.Provider]string, doi, publicID string) map[domain.Provider]string {
	if len(ids) == 0 {
		return nil
	}
	normDOI, hasDOI := domain.NormalizeDOI(doi)
	out := make(map[domain.Provider]string, len(ids))
	for provider, raw := range ids {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if hasDOI {
			if idDOI, ok := domain.NormalizeDOI(value); ok && idDOI == normDOI {
				continue
			}
			if strings.EqualFold(value, doi) || strings.EqualFold(value, normDOI) {
				continue
			}
		}
		if publicID != "" {
			providerID := string(provider) + ":" + value
			if strings.EqualFold(publicID, value) || strings.EqualFold(publicID, providerID) {
				continue
			}
		}
		out[provider] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// paperSources returns stable, deduplicated provider names for a work.
// ProviderRecords are preferred; other provider-bearing fields are a fallback.
func paperSources(w domain.Work) []domain.Provider {
	seen := make(map[domain.Provider]struct{})
	out := make([]domain.Provider, 0)

	add := func(p domain.Provider) {
		p = domain.Provider(strings.TrimSpace(string(p)))
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}

	for _, rec := range w.ProviderRecords {
		add(rec.Provider)
	}
	if len(out) > 0 {
		return out
	}

	if len(w.ExternalIDs) > 0 {
		keys := make([]string, 0, len(w.ExternalIDs))
		for p := range w.ExternalIDs {
			keys = append(keys, string(p))
		}
		sort.Strings(keys)
		for _, k := range keys {
			add(domain.Provider(k))
		}
	}
	for _, c := range w.FullTextCandidates {
		add(c.Provider)
	}
	if len(w.Provenance) > 0 {
		fields := make([]string, 0, len(w.Provenance))
		for field := range w.Provenance {
			fields = append(fields, field)
		}
		sort.Strings(fields)
		for _, field := range fields {
			for _, fs := range w.Provenance[field] {
				add(fs.Provider)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
