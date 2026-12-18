// Package mcpserver exposes application use cases as MCP tools.
package mcpserver

import (
	"fmt"
	"strings"

	"academic-search/internal/app"
	"academic-search/internal/domain"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// handlers holds the shared application service for tool callbacks.
type handlers struct {
	service *app.Service
}

// New creates an MCP server with the academic-search tools registered.
// name and version must be non-empty and service must be non-nil.
func New(name, version string, service *app.Service) (*server.MCPServer, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("server name is required")
	}
	if strings.TrimSpace(version) == "" {
		return nil, fmt.Errorf("server version is required")
	}
	if service == nil {
		return nil, fmt.Errorf("service is required")
	}

	s := server.NewMCPServer(
		name,
		version,
		server.WithToolCapabilities(false),
	)

	h := &handlers{service: service}
	registerTools(s, h)
	return s, nil
}

func registerTools(s *server.MCPServer, h *handlers) {
	s.AddTool(
		mcp.NewTool(
			"search_papers",
			mcp.WithDescription("Search by topic, author or individual journals. Set venues to exact titles, aliases (e.g. BOE, JACS, PRL, IEEE TAP, Adv. Mater.), IDs or valid ISSNs. Use list_venues to look up a title. group:cryogenics remains available. Sources include crossref, openalex, arxiv, doaj and jstage. Sort: relevance, year or citations. Repeat filters with next_cursor to continue; inspect failures and coverage_notes."),
			mcp.WithInputSchema[SearchPapersInput](),
			mcp.WithOutputSchema[ToolResult[SearchPapersOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Search Papers",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.searchPapers),
	)

	s.AddTool(
		mcp.NewTool(
			"get_paper",
			mcp.WithDescription("Resolve a paper by exactly one identifier"),
			mcp.WithInputSchema[GetPaperInput](),
			mcp.WithOutputSchema[ToolResult[Paper]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Get Paper",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.getPaper),
	)

	s.AddTool(
		mcp.NewTool(
			"list_venues",
			mcp.WithDescription("Look up individual journals by query (title, alias, ID or ISSN; exact match first, otherwise substring). Omit query for the full catalog. Use the returned IDs in venues. Optional scie and ei tags are journal-level snapshots, not paper-level indexing or live database access."),
			mcp.WithInputSchema[ListVenuesInput](),
			mcp.WithOutputSchema[ToolResult[ListVenuesOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "List Venues",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(false),
			}),
		),
		mcp.NewStructuredToolHandler(h.listVenues),
	)

	s.AddTool(
		mcp.NewTool(
			"find_fulltext",
			mcp.WithDescription("Find ranked PDF candidates and work_id by DOI or work ID. Set verify=true to check for an anonymously readable PDF even if a source already lists a link. A landing page is not a PDF."),
			mcp.WithInputSchema[FindFullTextInput](),
			mcp.WithOutputSchema[ToolResult[app.FullTextOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Find Full Text",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.findFullText),
	)

	s.AddTool(
		mcp.NewTool(
			"download_pdf",
			mcp.WithDescription("Download the best eligible PDF already issued for work_id (DOI or internal ID). Call find_fulltext first. To select a version, pass its exact candidate object."),
			mcp.WithInputSchema[DownloadPDFInput](),
			mcp.WithOutputSchema[ToolResult[domain.DownloadRecord]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Download PDF",
				ReadOnlyHint:    mcp.ToBoolPtr(false),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.downloadPDF),
	)

	s.AddTool(
		mcp.NewTool(
			"service_status",
			mcp.WithDescription("Report configured provider status"),
			mcp.WithInputSchema[ServiceStatusInput](),
			mcp.WithOutputSchema[ToolResult[ServiceStatusOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Service Status",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(false),
			}),
		),
		mcp.NewStructuredToolHandler(h.serviceStatus),
	)

	s.AddTool(
		mcp.NewTool(
			"research_start",
			mcp.WithDescription("Start a durable multi-source research run and execute one bounded step. Select individual journals in venues by title, alias, ID or ISSN, as in search_papers."),
			mcp.WithInputSchema[ResearchStartInput](),
			mcp.WithOutputSchema[ToolResult[app.ResearchStepOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Start Research",
				ReadOnlyHint:    mcp.ToBoolPtr(false),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.researchStart),
	)

	s.AddTool(
		mcp.NewTool(
			"research_continue",
			mcp.WithDescription("Continue a durable research run by one bounded step"),
			mcp.WithInputSchema[ResearchContinueInput](),
			mcp.WithOutputSchema[ToolResult[app.ResearchStepOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Continue Research",
				ReadOnlyHint:    mcp.ToBoolPtr(false),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(true),
			}),
		),
		mcp.NewStructuredToolHandler(h.researchContinue),
	)

	s.AddTool(
		mcp.NewTool(
			"research_status",
			mcp.WithDescription("Read coverage and state for a research run without spending quota"),
			mcp.WithInputSchema[ResearchStatusInput](),
			mcp.WithOutputSchema[ToolResult[app.ResearchStatusOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Research Status",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(false),
			}),
		),
		mcp.NewStructuredToolHandler(h.researchStatus),
	)

	s.AddTool(
		mcp.NewTool(
			"research_results",
			mcp.WithDescription("Page unique works from a durable research run"),
			mcp.WithInputSchema[ResearchResultsInput](),
			mcp.WithOutputSchema[ToolResult[ResearchResultsOutput]](),
			mcp.WithToolAnnotation(mcp.ToolAnnotation{
				Title:           "Research Results",
				ReadOnlyHint:    mcp.ToBoolPtr(true),
				DestructiveHint: mcp.ToBoolPtr(false),
				IdempotentHint:  mcp.ToBoolPtr(true),
				OpenWorldHint:   mcp.ToBoolPtr(false),
			}),
		),
		mcp.NewStructuredToolHandler(h.researchResults),
	)
}
