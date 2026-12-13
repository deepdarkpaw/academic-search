// Package provider defines upstream source contracts.
package provider

import (
	"context"

	"academic-search/internal/domain"
)

// SearchRequest is a provider-neutral scholarly search request.
type SearchRequest struct {
	Query          string
	VenueISSNs     []string
	Authors        []string
	FromYear       int
	ToYear         int
	OpenAccessOnly bool
	Sort           string // relevance (default), year, or citations
	Limit          int
	Cursor         string
}

// SearchPage is one provider page plus its opaque next cursor.
type SearchPage struct {
	Works      []domain.Work
	NextCursor string
	// Total is the provider-reported match count for the current query window.
	// Zero means the provider did not report a reliable total.
	Total int64
	// Scanned is how many upstream records were inspected on this page before
	// local post-filters. Zero means the adapter did not distinguish the two.
	Scanned int
	// Capped distinguishes reaching an enforced result window from exhausting matches.
	Capped bool
}

// RecordMetadata attaches source attribution to fields supplied by a single
// bibliographic record, before cross-source merging or venue resolution.
func RecordMetadata(w *domain.Work, record domain.ProviderRecord) {
	w.ProviderRecords = []domain.ProviderRecord{record}
	field := domain.FieldSource{Provider: record.Provider, RecordID: record.OriginalID, SourceURL: record.SourceURL, RetrievedAt: record.RetrievedAt}
	w.Provenance = map[string][]domain.FieldSource{"title": {field}}
	if w.DOI != "" {
		w.Provenance["doi"] = []domain.FieldSource{field}
	}
	if w.Year != 0 {
		w.Provenance["year"] = []domain.FieldSource{field}
	}
	if w.Abstract != "" {
		w.Provenance["abstract"] = []domain.FieldSource{field}
	}
	if len(w.Authors) > 0 {
		w.Provenance["authors"] = []domain.FieldSource{field}
	}
}

// Searcher searches one upstream source.
type Searcher interface {
	Name() domain.Provider
	Search(context.Context, SearchRequest) (SearchPage, error)
}

// Detailer resolves one DOI from an upstream source.
type Detailer interface {
	Name() domain.Provider
	GetByDOI(context.Context, string) (domain.Work, error)
}

// FullTextFinder discovers auditable full-text candidates for one DOI.
type FullTextFinder interface {
	Name() domain.Provider
	FindFullText(context.Context, string) ([]domain.FullTextCandidate, error)
}
