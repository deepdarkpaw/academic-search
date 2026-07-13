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
	Limit          int
	Cursor         string
}

// SearchPage is one provider page plus its opaque next cursor.
type SearchPage struct {
	Works      []domain.Work
	NextCursor string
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
