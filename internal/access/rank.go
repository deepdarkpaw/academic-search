package access

import (
	"sort"

	"academic-search/internal/domain"
)

type rankedCandidate struct {
	candidate domain.FullTextCandidate
	allowed   bool
}

// RankCandidates returns a deep, independent, stable-sorted copy of candidates.
// Ordering: allowed before denied; access category; version; confidence desc;
// then provider, URL, and landing page for deterministic ties.
// The input slice and its elements are never mutated.
func RankCandidates(candidates []domain.FullTextCandidate, creds Credentials) []domain.FullTextCandidate {
	if candidates == nil {
		return nil
	}

	items := make([]rankedCandidate, len(candidates))
	for i := range candidates {
		cloned := cloneCandidate(candidates[i])
		items[i] = rankedCandidate{
			candidate: cloned,
			allowed:   Evaluate(cloned, creds).Allowed,
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].allowed != items[j].allowed {
			return items[i].allowed // true before false
		}
		if ai, aj := accessRank(items[i].candidate.Rights.Access), accessRank(items[j].candidate.Rights.Access); ai != aj {
			return ai < aj
		}
		if vi, vj := versionRank(items[i].candidate.Version), versionRank(items[j].candidate.Version); vi != vj {
			return vi < vj
		}
		if items[i].candidate.Confidence != items[j].candidate.Confidence {
			return items[i].candidate.Confidence > items[j].candidate.Confidence
		}
		if items[i].candidate.Provider != items[j].candidate.Provider {
			return items[i].candidate.Provider < items[j].candidate.Provider
		}
		if items[i].candidate.URL != items[j].candidate.URL {
			return items[i].candidate.URL < items[j].candidate.URL
		}
		return items[i].candidate.LandingPageURL < items[j].candidate.LandingPageURL
	})

	out := make([]domain.FullTextCandidate, len(items))
	for i := range items {
		out[i] = items[i].candidate
	}
	return out
}

func accessRank(a domain.AccessCategory) int {
	switch a {
	case domain.AccessOpenLicense:
		return 0
	case domain.AccessOfficialAPI:
		return 1
	case domain.AccessFreeToRead:
		return 2
	case domain.AccessSubscription:
		return 3
	case domain.AccessUnknown:
		return 4
	case domain.AccessLandingPage:
		return 5
	default:
		return 6
	}
}

func versionRank(v domain.FullTextVersion) int {
	switch v {
	case domain.VersionPublished:
		return 0
	case domain.VersionAccepted:
		return 1
	case domain.VersionPreprint:
		return 2
	case domain.VersionUnknown:
		return 3
	default:
		return 4
	}
}

func cloneCandidate(c domain.FullTextCandidate) domain.FullTextCandidate {
	out := domain.FullTextCandidate{
		Provider:       c.Provider,
		URL:            c.URL,
		LandingPageURL: c.LandingPageURL,
		Version:        c.Version,
		Rights:         c.Rights,
		Auth:           c.Auth,
		ArtifactKind:   c.ArtifactKind,
		Confidence:     c.Confidence,
		MIMEType:       c.MIMEType,
	}
	if len(c.RequiredAuth) > 0 {
		out.RequiredAuth = append([]domain.AuthRequirement(nil), c.RequiredAuth...)
	}
	return out
}
