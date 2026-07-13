package mcpserver

import (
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
	Query          string            `json:"query"`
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

// GetPaperInput is the MCP input schema for get_paper.
type GetPaperInput struct {
	DOI        string `json:"doi,omitempty"`
	OpenAlexID string `json:"openalex_id,omitempty"`
	IEEEID     string `json:"ieee_id,omitempty"`
	ArXivID    string `json:"arxiv_id,omitempty"`
	InternalID string `json:"internal_id,omitempty"`
}

// ListVenuesInput is the MCP input schema for list_venues.
type ListVenuesInput struct{}

// ListVenuesOutput is the MCP output payload for list_venues.
type ListVenuesOutput struct {
	Venues []domain.Venue `json:"venues"`
}

// FindFullTextInput is the MCP input schema for find_fulltext.
// Exactly one of Work or DOI must be provided.
type FindFullTextInput struct {
	Work *domain.Work `json:"work,omitempty"`
	DOI  string       `json:"doi,omitempty"`
}

// DownloadPDFInput is the MCP input schema for download_pdf.
type DownloadPDFInput struct {
	WorkID    string                   `json:"work_id"`
	Candidate domain.FullTextCandidate `json:"candidate"`
	Filename  string                   `json:"filename,omitempty"`
}

// ServiceStatusInput is the MCP input schema for service_status.
type ServiceStatusInput struct{}

// ServiceStatusOutput is the MCP output payload for service_status.
type ServiceStatusOutput struct {
	Providers []app.ProviderStatus `json:"providers"`
}
