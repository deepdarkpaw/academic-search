package mcpserver

import (
	"context"
	"strings"

	"academic-search/internal/app"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"github.com/mark3labs/mcp-go/mcp"
)

const (
	msgSearchFailed     = "search failed"
	msgGetPaperFailed   = "get paper failed"
	msgFindFullText     = "find fulltext failed"
	msgDownloadFailed   = "download failed"
	msgListVenuesFailed = "list venues failed"
	msgStatusFailed     = "service status failed"
)

func toolSuccess[T any](data T) (ToolResult[T], error) {
	return ToolResult[T]{Data: &data}, nil
}

func toolFailure[T any](code apperr.Code, message string) (ToolResult[T], error) {
	if code == "" {
		code = apperr.CodeInternal
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = "operation failed"
	}
	return ToolResult[T]{
		Error: &ToolError{
			Code:    code,
			Message: msg,
		},
	}, nil
}

func toolFromErr[T any](err error, generic string) (ToolResult[T], error) {
	if err == nil {
		return ToolResult[T]{}, nil
	}
	return toolFailure[T](apperr.CodeOf(err), generic)
}

func (h *handlers) searchPapers(ctx context.Context, _ mcp.CallToolRequest, in SearchPapersInput) (ToolResult[SearchPapersOutput], error) {
	out, err := h.service.Search(ctx, app.SearchInput{
		Query:          in.Query,
		Venues:         in.Venues,
		Authors:        in.Authors,
		FromYear:       in.FromYear,
		ToYear:         in.ToYear,
		OpenAccessOnly: in.OpenAccessOnly,
		Sources:        in.Sources,
		Sort:           in.Sort,
		Limit:          in.Limit,
		Cursor:         in.Cursor,
	})
	if err != nil {
		return toolFromErr[SearchPapersOutput](err, msgSearchFailed)
	}
	return toolSuccess(SearchPapersOutputFromApp(out))
}

func (h *handlers) getPaper(ctx context.Context, _ mcp.CallToolRequest, in GetPaperInput) (ToolResult[Paper], error) {
	work, err := h.service.GetPaper(ctx, app.Identifier{
		DOI:        in.DOI,
		OpenAlexID: in.OpenAlexID,
		IEEEID:     in.IEEEID,
		ArXivID:    in.ArXivID,
		InternalID: in.InternalID,
	})
	if err != nil {
		return toolFromErr[Paper](err, msgGetPaperFailed)
	}
	return toolSuccess(PaperFromWork(work))
}

func (h *handlers) listVenues(_ context.Context, _ mcp.CallToolRequest, _ ListVenuesInput) (ToolResult[ListVenuesOutput], error) {
	if h.service == nil {
		return toolFailure[ListVenuesOutput](apperr.CodeInternal, msgListVenuesFailed)
	}
	return toolSuccess(ListVenuesOutput{Venues: h.service.ListVenues()})
}

func (h *handlers) findFullText(ctx context.Context, _ mcp.CallToolRequest, in FindFullTextInput) (ToolResult[app.FullTextOutput], error) {
	hasWork := in.Work != nil
	hasDOI := strings.TrimSpace(in.DOI) != ""
	if hasWork == hasDOI {
		return toolFailure[app.FullTextOutput](apperr.CodeInvalidArgument, "exactly one of work or doi is required")
	}

	var work domain.Work
	if hasDOI {
		resolved, err := h.service.GetPaper(ctx, app.Identifier{DOI: in.DOI})
		if err != nil {
			return toolFromErr[app.FullTextOutput](err, msgFindFullText)
		}
		work = resolved
	} else {
		refID := strings.TrimSpace(in.Work.ID)
		refDOI := strings.TrimSpace(in.Work.DOI)
		if refID == "" && refDOI == "" {
			return toolFailure[app.FullTextOutput](apperr.CodeInvalidArgument, "work.id or work.doi is required")
		}
		if refDOI != "" {
			doi, ok := domain.NormalizeDOI(refDOI)
			if !ok {
				return toolFailure[app.FullTextOutput](apperr.CodeInvalidArgument, "work.doi is invalid")
			}
			// A DOI is the canonical identity; ignore a redundant or conflicting ID.
			work = domain.Work{DOI: doi}
		} else {
			work = domain.Work{ID: refID}
		}
	}

	out, err := h.service.FindFullText(ctx, work)
	if err != nil {
		return toolFromErr[app.FullTextOutput](err, msgFindFullText)
	}
	return toolSuccess(out)
}

func (h *handlers) downloadPDF(ctx context.Context, _ mcp.CallToolRequest, in DownloadPDFInput) (ToolResult[domain.DownloadRecord], error) {
	// Intentionally do not log filename or candidate content (may include secrets/URLs).
	rec, err := h.service.DownloadPDF(ctx, in.WorkID, in.Candidate, in.Filename)
	if err != nil {
		return toolFromErr[domain.DownloadRecord](err, msgDownloadFailed)
	}
	return toolSuccess(rec)
}

func (h *handlers) serviceStatus(_ context.Context, _ mcp.CallToolRequest, _ ServiceStatusInput) (ToolResult[ServiceStatusOutput], error) {
	if h.service == nil {
		return toolFailure[ServiceStatusOutput](apperr.CodeInternal, msgStatusFailed)
	}
	return toolSuccess(ServiceStatusOutput{Providers: h.service.Status()})
}
