package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

type candidateEntry struct {
	workID    string
	candidate domain.FullTextCandidate
	expiresAt time.Time
	createdAt time.Time
}

// FindFullText collects, deduplicates, and ranks full-text candidates for a work.
func (s *Service) FindFullText(ctx context.Context, work domain.Work) (FullTextOutput, error) {
	if s == nil {
		return FullTextOutput{}, apperr.New(apperr.CodeInternal, "service is nil")
	}

	workID := strings.TrimSpace(work.ID)

	failures := make([]ProviderFailure, 0)
	doi, doiOK := domain.NormalizeDOI(work.DOI)
	if workID == "" && doiOK {
		workID = "doi:" + doi
	}
	candidates := s.knownCandidates(workID)
	if doiOK && len(s.fullTextFinders) > 0 {
		type finderResult struct {
			provider   domain.Provider
			candidates []domain.FullTextCandidate
			err        error
		}
		results := make([]finderResult, len(s.fullTextFinders))
		var wg sync.WaitGroup
		for i, f := range s.fullTextFinders {
			wg.Add(1)
			go func(i int, f interface {
				Name() domain.Provider
				FindFullText(context.Context, string) ([]domain.FullTextCandidate, error)
			}) {
				defer wg.Done()
				cs, err := f.FindFullText(ctx, doi)
				results[i] = finderResult{provider: f.Name(), candidates: cs, err: err}
			}(i, f)
		}
		wg.Wait()

		for _, res := range results {
			if res.err != nil {
				failures = append(failures, providerFailure(res.provider, "find_fulltext", res.err, "provider fulltext lookup failed"))
				continue
			}
			if len(res.candidates) > 0 {
				candidates = append(candidates, res.candidates...)
				s.registerCandidates(workID, res.candidates)
			}
		}
	}

	deduped := dedupeCandidates(candidates)
	ranked := access.RankCandidates(deduped, s.credentials)

	out := FullTextOutput{
		Candidates: ranked,
		Failures:   failures,
	}
	return FullTextOutput{
		Candidates: cloneCandidates(out.Candidates),
		Failures:   append([]ProviderFailure(nil), out.Failures...),
	}, nil
}

// DownloadPDF downloads a candidate through the configured downloader.
func (s *Service) DownloadPDF(ctx context.Context, workID string, candidate domain.FullTextCandidate, filename string) (domain.DownloadRecord, error) {
	if s == nil {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInternal, "service is nil")
	}
	if s.downloader == nil {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeProviderUnavailable, "downloader is not configured")
	}
	workID = strings.TrimSpace(workID)
	if workID == "" {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "work_id is required")
	}
	// Accept internal IDs (doi:...), raw DOIs, or resolver URL DOIs. Non-DOI IDs stay as-is.
	if doi, ok := domain.NormalizeDOI(workID); ok {
		workID = "doi:" + doi
	}
	if candidate.ResolvedArtifactKind() != domain.ArtifactPDF {
		return domain.DownloadRecord{}, apperr.New(apperr.CodePolicyDenied, "candidate is not a PDF artifact")
	}
	if !s.isKnownCandidate(workID, candidate) {
		return domain.DownloadRecord{}, apperr.New(apperr.CodePolicyDenied, "candidate was not issued by this service")
	}

	name := strings.TrimSpace(filename)
	if name == "" {
		name = derivePDFFilename(workID, candidate)
	}

	rec, err := s.downloader.Download(ctx, workID, candidate, name, cloneCredentials(s.credentials))
	if err != nil {
		code := apperr.CodeOf(err)
		return domain.DownloadRecord{}, apperr.New(code, "download failed")
	}
	return rec, nil
}

func (s *Service) registerSearchCandidates(works []domain.Work) {
	for _, work := range works {
		s.registerWorkCandidates(work)
	}
}

func (s *Service) registerWorkCandidates(work domain.Work) {
	ids := candidateWorkIDs(work)
	for _, id := range ids {
		s.registerCandidates(id, work.FullTextCandidates)
	}
}

func candidateWorkIDs(work domain.Work) []string {
	out := make([]string, 0, 3)
	seen := map[string]struct{}{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	add(work.ID)
	if doi, ok := domain.NormalizeDOI(work.DOI); ok {
		add("doi:" + doi)
	}
	return out
}

func (s *Service) registerCandidates(workID string, candidates []domain.FullTextCandidate) {
	workID = strings.TrimSpace(workID)
	if s == nil || workID == "" || len(candidates) == 0 {
		return
	}
	now := time.Now().UTC()
	s.candidateMu.Lock()
	defer s.candidateMu.Unlock()
	s.pruneCandidatesLocked(now)
	for _, candidate := range candidates {
		key := candidateRegistryKey(workID, candidate)
		s.candidates[key] = candidateEntry{
			workID: workID, candidate: candidate, createdAt: now, expiresAt: now.Add(s.candidateTTL),
		}
	}
	for len(s.candidates) > s.maxCandidates {
		oldestKey := ""
		var oldest time.Time
		for key, entry := range s.candidates {
			if oldestKey == "" || entry.createdAt.Before(oldest) || (entry.createdAt.Equal(oldest) && key < oldestKey) {
				oldestKey, oldest = key, entry.createdAt
			}
		}
		delete(s.candidates, oldestKey)
	}
}

func (s *Service) knownCandidates(workID string) []domain.FullTextCandidate {
	workID = strings.TrimSpace(workID)
	if s == nil || workID == "" {
		return nil
	}
	now := time.Now().UTC()
	s.candidateMu.Lock()
	defer s.candidateMu.Unlock()
	s.pruneCandidatesLocked(now)
	out := make([]domain.FullTextCandidate, 0)
	for _, entry := range s.candidates {
		if entry.workID == workID {
			out = append(out, entry.candidate)
		}
	}
	return out
}

func (s *Service) isKnownCandidate(workID string, candidate domain.FullTextCandidate) bool {
	if s == nil {
		return false
	}
	now := time.Now().UTC()
	key := candidateRegistryKey(strings.TrimSpace(workID), candidate)
	s.candidateMu.Lock()
	defer s.candidateMu.Unlock()
	s.pruneCandidatesLocked(now)
	entry, ok := s.candidates[key]
	return ok && entry.workID == strings.TrimSpace(workID)
}

func (s *Service) pruneCandidatesLocked(now time.Time) {
	for key, entry := range s.candidates {
		if !entry.expiresAt.After(now) {
			delete(s.candidates, key)
		}
	}
}

func candidateRegistryKey(workID string, candidate domain.FullTextCandidate) string {
	raw, _ := json.Marshal(candidate)
	sum := sha256.Sum256(append([]byte(workID+"\x00"), raw...))
	return hex.EncodeToString(sum[:])
}

func dedupeCandidates(in []domain.FullTextCandidate) []domain.FullTextCandidate {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]domain.FullTextCandidate, 0, len(in))
	for _, c := range in {
		key := string(c.Provider) + "\x00" + c.URL + "\x00" + c.LandingPageURL
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, c)
	}
	return out
}

func derivePDFFilename(workID string, candidate domain.FullTextCandidate) string {
	// Prefer DOI-looking work IDs, then generic work ID, then URL fragment.
	base := workID
	if strings.HasPrefix(base, "doi:") {
		base = strings.TrimPrefix(base, "doi:")
	}
	if base == "" {
		base = candidate.URL
	}
	if base == "" {
		base = "paper"
	}
	// Sanitize to a simple basename; downloader remains final validator.
	var b strings.Builder
	b.Grow(len(base) + 4)
	lastUnderscore := false
	for _, r := range base {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
			lastUnderscore = false
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
			lastUnderscore = r == '_'
		default:
			if b.Len() > 0 && !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	name := strings.Trim(b.String(), "._")
	if name == "" {
		name = "paper"
	}
	nameRunes := []rune(name)
	if len(nameRunes) > 80 {
		name = string(nameRunes[:80])
	}
	if !strings.HasSuffix(strings.ToLower(name), ".pdf") {
		name += ".pdf"
	}
	return name
}
