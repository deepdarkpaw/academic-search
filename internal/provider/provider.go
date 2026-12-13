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
