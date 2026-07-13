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

// New creates an MCP server with the six academic-search tools registered.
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
			mcp.WithDescription("Search scholarly papers across configured providers"),
			mcp.WithInputSchema[SearchPapersInput](),
			mcp.WithOutputSchema[ToolResult[app.SearchOutput]](),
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
			mcp.WithOutputSchema[ToolResult[domain.Work]](),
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
			mcp.WithDescription("List configured target venues"),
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
			mcp.WithDescription("Find ranked full-text candidates for a work or DOI"),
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
			mcp.WithDescription("Download a full-text PDF candidate for a work"),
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
}
