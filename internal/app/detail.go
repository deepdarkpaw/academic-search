package app

import (
	"context"
	"strings"
	"sync"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// GetPaper resolves exactly one identifier into a normalized Work.
func (s *Service) GetPaper(ctx context.Context, id Identifier) (domain.Work, error) {
	if s == nil {
		return domain.Work{}, apperr.New(apperr.CodeInternal, "service is nil")
	}

	kind, value, err := normalizeIdentifier(id)
	if err != nil {
		return domain.Work{}, err
	}

	switch kind {
	case "doi":
		return s.getByDOI(ctx, value)
	case "openalex":
		if s.openAlex == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "openalex getter is not configured")
		}
		work, err := s.openAlex.GetByID(ctx, value)
		if err != nil {
			return domain.Work{}, mapDetailError(err, "openalex detail failed")
		}
		s.registerCandidates(work.ID, work.FullTextCandidates)
		return cloneWork(work), nil
	case "ieee":
		if s.ieee == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "ieee getter is not configured")
		}
		work, err := s.ieee.GetByArticleID(ctx, value)
		if err != nil {
			return domain.Work{}, mapDetailError(err, "ieee detail failed")
		}
		s.registerCandidates(work.ID, work.FullTextCandidates)
		return cloneWork(work), nil
	case "arxiv":
		if s.arXiv == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "arxiv getter is not configured")
		}
		work, err := s.arXiv.GetByArXivID(ctx, value)
		if err != nil {
			return domain.Work{}, mapDetailError(err, "arxiv detail failed")
		}
		s.registerCandidates(work.ID, work.FullTextCandidates)
		return cloneWork(work), nil
	default:
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "unsupported identifier")
	}
}

func (s *Service) getByDOI(ctx context.Context, doi string) (domain.Work, error) {
	if len(s.doiResolvers) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "no doi resolvers configured")
	}

	type result struct {
		work domain.Work
		err  error
	}
	results := make([]result, len(s.doiResolvers))
	var wg sync.WaitGroup
	for i, r := range s.doiResolvers {
		wg.Add(1)
		go func(i int, r interface {
			Name() domain.Provider
			GetByDOI(context.Context, string) (domain.Work, error)
		}) {
			defer wg.Done()
			w, err := r.GetByDOI(ctx, doi)
			results[i] = result{work: w, err: err}
		}(i, r)
	}
	wg.Wait()

	successes := make([]domain.Work, 0, len(results))
	var lastErr error
	var lastCode apperr.Code
	foundNotFound := false
	for _, res := range results {
		if res.err != nil {
			lastErr = res.err
			lastCode = apperr.CodeOf(res.err)
			if lastCode == apperr.CodeNotFound {
				foundNotFound = true
			}
			continue
		}
		successes = append(successes, res.work)
	}
	if len(successes) == 0 {
		if lastErr == nil {
			return domain.Work{}, apperr.New(apperr.CodeNotFound, "paper not found")
		}
		// Prefer not_found when that was the last/stable code; otherwise map generically.
		if foundNotFound {
			return domain.Work{}, apperr.New(apperr.CodeNotFound, "paper not found")
		}
		return domain.Work{}, apperr.New(lastCode, "doi resolution failed")
	}

	merged := domain.MergeWorks(successes)
	if len(merged) == 0 {
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "paper not found")
	}
	work := cloneWork(merged[0])
	s.registerCandidates(work.ID, work.FullTextCandidates)
	return work, nil
}

func normalizeIdentifier(id Identifier) (kind, value string, err error) {
	doi := strings.TrimSpace(id.DOI)
	openAlex := strings.TrimSpace(id.OpenAlexID)
	ieee := strings.TrimSpace(id.IEEEID)
	arxiv := strings.TrimSpace(id.ArXivID)
	internal := strings.TrimSpace(id.InternalID)

	set := 0
	if doi != "" {
		set++
	}
	if openAlex != "" {
		set++
	}
	if ieee != "" {
		set++
	}
	if arxiv != "" {
		set++
	}
	if internal != "" {
		set++
	}
	if set == 0 {
		return "", "", apperr.New(apperr.CodeInvalidArgument, "exactly one identifier is required")
	}
	if set > 1 {
		return "", "", apperr.New(apperr.CodeInvalidArgument, "exactly one identifier is required")
	}

	if internal != "" {
		return parseInternalID(internal)
	}
	if doi != "" {
		norm, ok := domain.NormalizeDOI(doi)
		if !ok {
			return "", "", apperr.New(apperr.CodeInvalidArgument, "invalid doi")
		}
		return "doi", norm, nil
	}
	if openAlex != "" {
		return "openalex", openAlex, nil
	}
	if ieee != "" {
		return "ieee", ieee, nil
	}
	return "arxiv", arxiv, nil
}

func parseInternalID(raw string) (kind, value string, err error) {
	raw = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(raw, "doi:"):
		doi := strings.TrimSpace(strings.TrimPrefix(raw, "doi:"))
		norm, ok := domain.NormalizeDOI(doi)
		if !ok {
			return "", "", apperr.New(apperr.CodeInvalidArgument, "invalid internal doi id")
		}
		return "doi", norm, nil
	case strings.HasPrefix(raw, "openalex:"):
		v := strings.TrimSpace(strings.TrimPrefix(raw, "openalex:"))
		if v == "" {
			return "", "", apperr.New(apperr.CodeInvalidArgument, "invalid internal openalex id")
		}
		return "openalex", v, nil
	case strings.HasPrefix(raw, "ieee:"):
		v := strings.TrimSpace(strings.TrimPrefix(raw, "ieee:"))
		if v == "" {
			return "", "", apperr.New(apperr.CodeInvalidArgument, "invalid internal ieee id")
		}
		return "ieee", v, nil
	case strings.HasPrefix(raw, "arxiv:"):
		v := strings.TrimSpace(strings.TrimPrefix(raw, "arxiv:"))
		if v == "" {
			return "", "", apperr.New(apperr.CodeInvalidArgument, "invalid internal arxiv id")
		}
		return "arxiv", v, nil
	default:
		return "", "", apperr.New(apperr.CodeInvalidArgument, "unsupported internal id prefix")
	}
}

func mapDetailError(err error, generic string) error {
	if err == nil {
		return nil
	}
	code := apperr.CodeOf(err)
	msg := strings.TrimSpace(generic)
	if msg == "" {
		msg = "provider detail failed"
	}
	// Preserve stable code without echoing raw provider text.
	return apperr.New(code, msg)
}
