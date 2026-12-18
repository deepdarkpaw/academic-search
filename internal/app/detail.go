package app

import (
	"context"
	"strings"
	"sync"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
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
	case "openalex", "doaj":
		getter := s.openAlex
		if kind == "doaj" {
			getter = s.doaj
		}
		if getter == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, kind+" getter is not configured")
		}
		var work domain.Work
		err := s.executor.Run(ctx, domain.Provider(kind), func(ctx context.Context) error {
			var err error
			work, err = getter.GetByID(ctx, value)
			return err
		})
		if err != nil {
			return domain.Work{}, mapDetailError(err, kind+" detail failed")
		}
		s.resolveWorkVenue(&work)
		s.registerWorkCandidates(work)
		return cloneWork(work), nil
	case "ieee":
		if s.ieee == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "ieee getter is not configured")
		}
		work, err := s.ieee.GetByArticleID(ctx, value)
		if err != nil {
			return domain.Work{}, mapDetailError(err, "ieee detail failed")
		}
		s.resolveWorkVenue(&work)
		s.registerWorkCandidates(work)
		return cloneWork(work), nil
	case "arxiv":
		if s.arXiv == nil {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "arxiv getter is not configured")
		}
		work, err := s.arXiv.GetByArXivID(ctx, value)
		if err != nil {
			return domain.Work{}, mapDetailError(err, "arxiv detail failed")
		}
		s.registerWorkCandidates(work)
		return cloneWork(work), nil
	default:
		return domain.Work{}, apperr.New(apperr.CodeInvalidArgument, "unsupported identifier")
	}
}

func (s *Service) getByDOI(ctx context.Context, doi string) (domain.Work, error) {
	works, failures := s.resolveDOI(ctx, doi, nil)
	if len(works) == 0 {
		if len(failures) == 0 {
			return domain.Work{}, apperr.New(apperr.CodeProviderUnavailable, "no applicable DOI resolver")
		}
		for _, f := range failures {
			if f.Code != apperr.CodeNotFound {
				return domain.Work{}, apperr.New(f.Code, "DOI resolution failed")
			}
		}
		return domain.Work{}, apperr.New(apperr.CodeNotFound, "paper not found")
	}
	work := domain.MergeWorks(works)[0]
	s.registerWorkCandidates(work)
	return work, nil
}

// resolveDOI is shared by metadata and full-text lookups. A search result from
// a journal-specific site is not proof that it matches the requested DOI.
func (s *Service) resolveDOI(ctx context.Context, doi string, skip map[domain.Provider]bool) ([]domain.Work, []ProviderFailure) {
	var resolvers []provider.Detailer
	for _, r := range s.doiResolvers {
		if !skip[r.Name()] && handlesDOI(r.Name(), doi) {
			resolvers = append(resolvers, r)
		}
	}
	works := make([]domain.Work, len(resolvers))
	errs := make([]error, len(resolvers))
	var wg sync.WaitGroup
	for i, r := range resolvers {
		wg.Go(func() {
			errs[i] = s.executor.Run(ctx, r.Name(), func(ctx context.Context) error {
				var err error
				works[i], err = r.GetByDOI(ctx, doi)
				return err
			})
		})
	}
	wg.Wait()
	var failures []ProviderFailure
	matched := works[:0]
	for i, work := range works {
		err := errs[i]
		if normalized, ok := domain.NormalizeDOI(work.DOI); err == nil && (!ok || normalized != doi) {
			err = apperr.New(apperr.CodeNotFound, "no exact DOI match")
		}
		if err != nil {
			failures = append(failures, providerFailure(resolvers[i].Name(), "get_paper", err, "provider DOI lookup failed"))
			continue
		}
		s.resolveWorkVenue(&work)
		matched = append(matched, work)
	}
	return matched, failures
}

func handlesDOI(name domain.Provider, doi string) bool {
	switch name {
	case domain.ProviderArXiv:
		return strings.HasPrefix(doi, "10.48550/arxiv.")
	case domain.ProviderCrossref:
		return !strings.HasPrefix(doi, "10.48550/arxiv.") // arXiv DOIs are registered with DataCite.
	case domain.ProviderCambridge:
		return strings.HasPrefix(doi, "10.1017/")
	case domain.ProviderHPLPB:
		return strings.HasPrefix(doi, "10.11884/") || strings.HasPrefix(doi, "10.3788/hplpb")
	case domain.ProviderSciEngine:
		return strings.HasPrefix(doi, "10.3788/irla")
	default:
		return true
	}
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
	case strings.HasPrefix(raw, "doaj:"):
		return "doaj", strings.TrimPrefix(raw, "doaj:"), nil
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
