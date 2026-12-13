package unpaywall

import (
	"strings"
	"time"

	"academic-search/internal/domain"
)

type unpaywallResponse struct {
	DOI            string              `json:"doi"`
	IsOA           bool                `json:"is_oa"`
	OAStatus       string              `json:"oa_status"`
	BestOALocation *unpaywallLocation  `json:"best_oa_location"`
	OALocations    []unpaywallLocation `json:"oa_locations"`
}

type unpaywallLocation struct {
	URL               string `json:"url"`
	URLForPDF         string `json:"url_for_pdf"`
	URLForLandingPage string `json:"url_for_landing_page"`
	License           string `json:"license"`
	Version           string `json:"version"`
	HostType          string `json:"host_type"`
	IsBest            bool   `json:"is_best"`
	Evidence          string `json:"evidence"`
	EndpointID        string `json:"endpoint_id"`
	PMHID             string `json:"pmh_id"`
}

func mapCandidates(payload unpaywallResponse, retrievedAt time.Time) []domain.FullTextCandidate {
	// Collect best first, then remaining locations, preserving best on collision.
	type orderedLoc struct {
		loc     unpaywallLocation
		isBest  bool
		fromAll bool
	}

	order := make([]orderedLoc, 0, 1+len(payload.OALocations))
	if payload.BestOALocation != nil {
		order = append(order, orderedLoc{loc: *payload.BestOALocation, isBest: true})
	}
	for _, loc := range payload.OALocations {
		// Locations already present via best are still processed for dedupe;
		// best wins because it is inserted first and not overwritten.
		order = append(order, orderedLoc{loc: loc, isBest: loc.IsBest, fromAll: true})
	}

	if len(order) == 0 {
		// is_oa=false with no locations is a successful empty result.
		return nil
	}

	byKey := make(map[string]domain.FullTextCandidate, len(order))
	keys := make([]string, 0, len(order))
	for _, item := range order {
		cand, ok := candidateFromLocation(item.loc, item.isBest || (!item.fromAll), payload.IsOA, retrievedAt)
		if !ok {
			continue
		}
		key := candidateKey(cand)
		if key == "" {
			continue
		}
		if _, exists := byKey[key]; exists {
			// Preserve the first (best-preferred) candidate on collision.
			continue
		}
		byKey[key] = cand
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil
	}
	out := make([]domain.FullTextCandidate, 0, len(keys))
	for _, key := range keys {
		out = append(out, byKey[key])
	}
	return out
}

func candidateFromLocation(loc unpaywallLocation, isBest, isOA bool, retrievedAt time.Time) (domain.FullTextCandidate, bool) {
	pdfURL := strings.TrimSpace(loc.URLForPDF)
	landing := strings.TrimSpace(loc.URLForLandingPage)
	if landing == "" {
		// Generic url is landing/fallback only — never treated as a PDF URL.
		landing = strings.TrimSpace(loc.URL)
	}
	if pdfURL == "" && landing == "" {
		return domain.FullTextCandidate{}, false
	}

	confidence := 0.8
	if isBest {
		confidence = 0.95
	}

	cand := domain.FullTextCandidate{
		Provider:       domain.ProviderUnpaywall,
		LandingPageURL: landing,
		Version:        mapVersion(loc.Version),
		Rights:         rightsFromLocation(loc, isOA, retrievedAt),
		Auth:           domain.AuthNone,
		Confidence:     confidence,
	}
	if pdfURL != "" {
		cand.URL = pdfURL
		cand.MIMEType = "application/pdf"
	} else {
		cand.ArtifactKind = domain.ArtifactLanding
	}
	return cand, true
}

func candidateKey(cand domain.FullTextCandidate) string {
	// Dedupe by normalized (URL, landing URL).
	return strings.ToLower(strings.TrimSpace(cand.URL)) + "\x00" +
		strings.ToLower(strings.TrimSpace(cand.LandingPageURL))
}

func rightsFromLocation(loc unpaywallLocation, isOA bool, retrievedAt time.Time) domain.RightsStatus {
	license := strings.TrimSpace(loc.License)
	evidence := strings.TrimSpace(loc.Evidence)
	rights := domain.RightsStatus{
		Access:   domain.AccessUnknown,
		License:  license,
		Evidence: evidence,
	}
	if license != "" || evidence != "" || isOA {
		rights.VerifiedAt = retrievedAt
	}

	if license != "" && isRecognizedOpenLicense(license) {
		rights.Access = domain.AccessOpenLicense
		return rights
	}
	// Never promote availability alone to open_license.
	if isOA {
		rights.Access = domain.AccessFreeToRead
		if rights.Evidence == "" {
			rights.Evidence = "unpaywall is_oa=true"
		}
	}
	return rights
}

func isRecognizedOpenLicense(license string) bool {
	lower := strings.ToLower(strings.TrimSpace(license))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "creativecommons.org/licenses/") ||
		strings.Contains(lower, "creativecommons.org/publicdomain/") {
		return true
	}
	switch {
	case strings.HasPrefix(lower, "cc-"),
		strings.HasPrefix(lower, "cc_"),
		lower == "cc0",
		lower == "cc0-1.0",
		strings.Contains(lower, "public-domain"),
		strings.Contains(lower, "publicdomain"),
		strings.Contains(lower, "public domain"):
		return true
	default:
		return false
	}
}

func mapVersion(raw string) domain.FullTextVersion {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "publishedversion", "published":
		return domain.VersionPublished
	case "acceptedversion", "accepted":
		return domain.VersionAccepted
	case "submittedversion", "submitted", "preprint":
		return domain.VersionPreprint
	default:
		return domain.VersionUnknown
	}
}
