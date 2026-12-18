package mcpserver

import (
	"context"
	"strings"
	"time"

	"academic-search/internal/app"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"github.com/mark3labs/mcp-go/mcp"
)

const (
	msgSearchFailed     = "search failed"
	msgGetPaperFailed   = "get paper failed"
	msgFindFullText     = "find fulltext failed"
	msgListVenuesFailed = "list venues failed"
	msgStatusFailed     = "service status failed"
	msgResearchFailed   = "research failed"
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

func (h *handlers) listVenues(_ context.Context, _ mcp.CallToolRequest, in ListVenuesInput) (ToolResult[ListVenuesOutput], error) {
	if h.service == nil {
		return toolFailure[ListVenuesOutput](apperr.CodeInternal, msgListVenuesFailed)
	}
	return toolSuccess(ListVenuesOutput{Venues: h.service.ListVenues(in.Query)})
}

func (h *handlers) findFullText(ctx context.Context, _ mcp.CallToolRequest, in FindFullTextInput) (ToolResult[app.FullTextOutput], error) {
	hasWork := in.Work != nil
	hasDOI := strings.TrimSpace(in.DOI) != ""
	if hasWork == hasDOI {
		return toolFailure[app.FullTextOutput](apperr.CodeInvalidArgument, "exactly one of work or doi is required")
	}

	var work domain.Work
	if hasDOI {
		work.DOI = in.DOI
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

	out, err := h.service.FindFullText(ctx, work, in.Verify)
	if err != nil {
		return toolFromErr[app.FullTextOutput](err, msgFindFullText)
	}
	return toolSuccess(out)
}

func (h *handlers) downloadPDF(ctx context.Context, _ mcp.CallToolRequest, in DownloadPDFInput) (ToolResult[domain.DownloadRecord], error) {
	// Intentionally do not log filename or candidate content (may include secrets/URLs).
	var rec domain.DownloadRecord
	var err error
	if in.Candidate == nil {
		rec, err = h.service.DownloadBestPDF(ctx, in.WorkID, in.Filename)
	} else {
		rec, err = h.service.DownloadPDF(ctx, in.WorkID, *in.Candidate, in.Filename)
	}
	if err != nil {
		code := apperr.CodeOf(err)
		// Never echo provider errors, signed URLs or credentials.
		return toolFailure[domain.DownloadRecord](code, app.PDFErrorMessage(code))
	}
	return toolSuccess(rec)
}

func (h *handlers) researchStart(ctx context.Context, _ mcp.CallToolRequest, in ResearchStartInput) (ToolResult[app.ResearchStepOutput], error) {
	out, err := h.service.StartResearch(ctx, app.ResearchStartInput{
		Query:          in.Query,
		QueryVariants:  in.QueryVariants,
		Venues:         in.Venues,
		Authors:        in.Authors,
		FromYear:       in.FromYear,
		ToYear:         in.ToYear,
		OpenAccessOnly: in.OpenAccessOnly,
		Sources:        in.Sources,
		Sort:           in.Sort,
		IdempotencyKey: in.IdempotencyKey,
		MaxRequests:    in.MaxRequests,
		TimeBudget:     time.Duration(in.TimeBudgetMS) * time.Millisecond,
		MaxRecords:     in.MaxRecords,
	})
	if err != nil {
		return toolFromErr[app.ResearchStepOutput](err, msgResearchFailed)
	}
	return toolSuccess(out)
}

func (h *handlers) researchContinue(ctx context.Context, _ mcp.CallToolRequest, in ResearchContinueInput) (ToolResult[app.ResearchStepOutput], error) {
	out, err := h.service.ContinueResearch(ctx, app.ResearchContinueInput{
		RunID:       in.RunID,
		StepID:      in.StepID,
		MaxRequests: in.MaxRequests,
		TimeBudget:  time.Duration(in.TimeBudgetMS) * time.Millisecond,
	})
	if err != nil {
		return toolFromErr[app.ResearchStepOutput](err, msgResearchFailed)
	}
	return toolSuccess(out)
}

func (h *handlers) researchStatus(ctx context.Context, _ mcp.CallToolRequest, in ResearchStatusInput) (ToolResult[app.ResearchStatusOutput], error) {
	out, err := h.service.ResearchStatus(ctx, in.RunID)
	if err != nil {
		return toolFromErr[app.ResearchStatusOutput](err, msgResearchFailed)
	}
	return toolSuccess(out)
}

func (h *handlers) researchResults(ctx context.Context, _ mcp.CallToolRequest, in ResearchResultsInput) (ToolResult[ResearchResultsOutput], error) {
	out, err := h.service.ResearchResults(ctx, in.RunID, in.Sort, in.Offset, in.Limit)
	if err != nil {
		return toolFromErr[ResearchResultsOutput](err, msgResearchFailed)
	}
	works := make([]Paper, 0, len(out.Works))
	for _, w := range out.Works {
		works = append(works, PaperFromWork(w))
	}
	return toolSuccess(ResearchResultsOutput{Works: works, Total: out.Total, NextOffset: out.NextOffset})
}

func (h *handlers) serviceStatus(_ context.Context, _ mcp.CallToolRequest, _ ServiceStatusInput) (ToolResult[ServiceStatusOutput], error) {
	if h.service == nil {
		return toolFailure[ServiceStatusOutput](apperr.CodeInternal, msgStatusFailed)
	}
	return toolSuccess(ServiceStatusOutput{Providers: h.service.Status()})
}
