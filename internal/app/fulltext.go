package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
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
func (s *Service) FindFullText(ctx context.Context, work domain.Work, verify bool) (FullTextOutput, error) {
	if s == nil {
		return FullTextOutput{}, apperr.New(apperr.CodeInternal, "service is nil")
	}

	// A client may only select an identity, never supply candidate data.
	workID := strings.TrimSpace(work.ID)
	doi, doiOK := domain.NormalizeDOI(work.DOI)
	if strings.TrimSpace(work.DOI) != "" && !doiOK {
		return FullTextOutput{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}
	if !doiOK {
		doi, doiOK = domain.NormalizeDOI(workID)
	}
	if doiOK {
		workID = "doi:" + doi
	}
	candidates := s.knownCandidates(workID)
	if !doiOK && workID != "" && len(candidates) == 0 {
		resolved, err := s.GetPaper(ctx, Identifier{InternalID: workID})
		if err != nil {
			return FullTextOutput{}, err
		}
		candidates = resolved.FullTextCandidates
		doi, doiOK = domain.NormalizeDOI(resolved.DOI)
	}
	var failures []ProviderFailure
	if doiOK {
		// Reuse known index locations, but still resolve publisher search cards
		// that only hold a landing page. Skip only sources already represented.
		skip := make(map[domain.Provider]bool)
		for _, c := range candidates {
			if c.Provider == domain.ProviderOpenAlex || c.Provider == domain.ProviderCrossref || c.URL != "" {
				skip[c.Provider] = true
			}
		}
		works, errs := s.resolveDOI(ctx, doi, skip)
		failures = append(failures, errs...)
		for _, detail := range works {
			candidates = append(candidates, detail.FullTextCandidates...)
		}
	}
	if doiOK && len(s.fullTextFinders) > 0 {
		type finderResult struct {
			provider   domain.Provider
			candidates []domain.FullTextCandidate
			err        error
		}
		results := make([]finderResult, len(s.fullTextFinders))
		var wg sync.WaitGroup
		for i, f := range s.fullTextFinders {
			wg.Go(func() {
				var cs []domain.FullTextCandidate
				err := s.executor.Run(ctx, f.Name(), func(ctx context.Context) error {
					var err error
					cs, err = f.FindFullText(ctx, doi)
					return err
				})
				results[i] = finderResult{provider: f.Name(), candidates: cs, err: err}
			})
		}
		wg.Wait()

		for _, res := range results {
			if res.err != nil {
				failures = append(failures, providerFailure(res.provider, "find_fulltext", res.err, "provider fulltext lookup failed"))
				continue
			}
			candidates = append(candidates, res.candidates...)
		}
	}

	// A DOI can be registered outside the metadata indexes (for example,
	// Chinese journal articles). Resolve it at the official resolver instead
	// of interpreting an empty metadata result as absence of a public PDF.
	if len(candidates) == 0 && doiOK && s.pdfResolver != nil {
		for _, segment := range strings.Split(doi, "/") {
			if segment == "." || segment == ".." || strings.Contains(segment, `\`) {
				return FullTextOutput{}, apperr.New(apperr.CodeInvalidArgument, "invalid DOI path segment")
			}
		}
		landing := url.URL{Scheme: "https", Host: "doi.org", Path: "/" + doi}
		candidates = append(candidates, domain.FullTextCandidate{
			Provider: domain.ProviderDOI, LandingPageURL: landing.String(), ArtifactKind: domain.ArtifactLanding,
			Version: domain.VersionUnknown, Auth: domain.AuthNone, Rights: domain.RightsStatus{Access: domain.AccessUnknown},
		})
	}
	ranked := dedupeCandidates(access.RankCandidates(candidates, s.credentials))
	if s.pdfResolver != nil && len(ranked) > 0 && (verify || !access.Evaluate(ranked[0], s.credentials).Allowed) {
		verified, errs := s.resolvePublicPDF(ctx, workID, doi, ranked)
		failures = append(failures, errs...)
		if verified != nil {
			ranked = append([]domain.FullTextCandidate{*verified}, ranked...)
		}
		ranked = dedupeCandidates(access.RankCandidates(ranked, s.credentials))
	}
	if ranked == nil {
		ranked = []domain.FullTextCandidate{}
	}
	s.registerCandidates(workID, ranked)
	if doiOK && workID != "doi:"+doi {
		s.registerCandidates("doi:"+doi, ranked)
	}
	return FullTextOutput{WorkID: workID, Candidates: ranked, Failures: failures}, nil
}

// resolvePublicPDF is bounded even if an upstream record has many locations.
// Only the resolver can establish public readability for an unknown link.
func (s *Service) resolvePublicPDF(ctx context.Context, workID, doi string, candidates []domain.FullTextCandidate) (*domain.FullTextCandidate, []ProviderFailure) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var failures []ProviderFailure
	for i, cand := range candidates {
		if len(failures) >= 3 || ctx.Err() != nil {
			break
		}
		kind := cand.ResolvedArtifactKind()
		if cand.RequiresCredentials() || cand.Rights.Access == domain.AccessSubscription || cand.Rights.Access == domain.AccessOfficialAPI ||
			(kind != domain.ArtifactPDF && kind != domain.ArtifactLanding && kind != domain.ArtifactHTML) {
			continue
		}
		verified, err := s.pdfResolver.ResolvePublicPDF(ctx, doi, cand)
		if err != nil {
			code := pdfErrorCode(err)
			failures = append(failures, ProviderFailure{Provider: cand.Provider, Operation: "resolve_pdf", Code: code, Message: PDFErrorMessage(code)})
			if cand.PDFVerified {
				// A failed recheck must not keep an old verification ahead of a
				// newly verified copy in the automatic download selection.
				s.revokeVerifiedURL(workID, doi, cand.URL)
				candidates[i].PDFVerified = false
				candidates[i].Rights = domain.RightsStatus{Access: domain.AccessUnknown, Evidence: "PDF recheck failed"}
			}
			continue
		}
		return &verified, failures
	}
	return nil, failures
}

// DownloadBestPDF selects one previously issued, eligible PDF. It does not
// accept arbitrary URLs, trigger discovery or try a different version on error.
func (s *Service) DownloadBestPDF(ctx context.Context, workID, filename string) (domain.DownloadRecord, error) {
	if s == nil {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInternal, "service is nil")
	}
	if strings.TrimSpace(workID) == "" {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "work_id is required")
	}
	if doi, ok := domain.NormalizeDOI(workID); ok {
		workID = "doi:" + doi
	}
	ranked := access.RankCandidates(s.knownCandidates(workID), s.credentials)
	if len(ranked) == 0 {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeNotFound, "no issued candidates; call find_fulltext first")
	}
	if decision := access.Evaluate(ranked[0], s.credentials); !decision.Allowed {
		return domain.DownloadRecord{}, apperr.New(decision.Code, decision.Reason)
	}
	return s.DownloadPDF(ctx, workID, ranked[0], filename)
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
		code := pdfErrorCode(err)
		return domain.DownloadRecord{}, apperr.New(code, PDFErrorMessage(code))
	}
	return rec, nil
}

func pdfErrorCode(err error) apperr.Code {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return apperr.CodeInterrupted
	}
	return apperr.CodeOf(err)
}

// PDFErrorMessage exposes a stable explanation without upstream bodies or URLs.
func PDFErrorMessage(code apperr.Code) string {
	switch code {
	case apperr.CodeSyntheticDNS:
		return "DNS returned Fake-IP addresses; configure ACADEMIC_SEARCH_DOWNLOAD_DOH_URL or use public DNS for these hosts"
	case apperr.CodePolicyDenied:
		return "use an unmodified, issued PDF candidate with permitted access and a public network address"
	case apperr.CodeNotFound:
		return "no current candidate or resource not found; run find_fulltext again"
	case apperr.CodeAuthRequired:
		return "the source requires authentication"
	case apperr.CodeBrowserVerificationRequired, apperr.CodeCaptcha:
		return "the publisher requires browser verification"
	case apperr.CodeNotPDF:
		return "the source did not return a PDF"
	case apperr.CodeUpstreamRejected:
		return "the source rejected this PDF request (HTTP 406); use a verified repository copy if available"
	case apperr.CodeCorrupted:
		return "PDF structure or completeness check failed"
	case apperr.CodeInterrupted:
		return "transfer interrupted or timed out; retry the same candidate and filename to resume when supported"
	case apperr.CodeRateLimited:
		return "source rate limited the request; retry later"
	case apperr.CodePaywalled:
		return "the publisher requires paid access"
	case apperr.CodeStorage:
		return "check the download directory, disk space and database permissions"
	case apperr.CodeInvalidArgument:
		return "check the work ID, filename and configured file size limit"
	default:
		return "could not retrieve a PDF from this source"
	}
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

func (s *Service) revokeVerifiedURL(workID, doi, target string) {
	s.candidateMu.Lock()
	defer s.candidateMu.Unlock()
	for key, entry := range s.candidates {
		if (entry.workID == workID || (doi != "" && entry.workID == "doi:"+doi)) && entry.candidate.PDFVerified && entry.candidate.URL == target {
			delete(s.candidates, key)
		}
	}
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
		// Rank first: for identical anonymous URLs keep the best evidence,
		// not a random registry entry. Authenticated grants stay provider-bound.
		key := string(c.ResolvedArtifactKind()) + "\x00" + c.URL
		if c.URL == "" {
			key += c.LandingPageURL
		}
		if c.Auth != domain.AuthNone || len(c.RequiredAuth) != 0 {
			key += "\x00" + string(c.Provider) + "\x00" + string(c.Auth)
		}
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
