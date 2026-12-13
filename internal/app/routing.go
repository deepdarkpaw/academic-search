package app

import (
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// resolveWorkVenue turns provider metadata into a catalog ID before merging.
func (s *Service) resolveWorkVenue(work *domain.Work) {
	if work.VenueID == "" {
		for _, issn := range work.VenueISSNs {
			if v, ok := s.venues.Resolve(issn); ok {
				work.VenueID = v.ID
				break
			}
		}
	}
	work.VenueISSNs = nil
}

// venueScope is one upstream journal filter with its independent paging key.
type venueScope struct {
	key   string
	issns []string
}

func (s *Service) resolveSearchVenues(values []string) ([]resolvedVenue, error) {
	resolved := make([]resolvedVenue, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		v, ok := s.venues.Resolve(raw)
		if !ok {
			return nil, apperr.New(apperr.CodeInvalidArgument, "unknown venue")
		}
		if _, exists := seen[v.ID]; exists {
			continue
		}
		seen[v.ID] = struct{}{}
		resolved = append(resolved, resolvedVenue{Venue: v, ISSNs: append([]string(nil), v.ISSNs...)})
	}
	return resolved, nil
}

// venueSearchScopes shares publisher routing between preview and durable search.
func venueSearchScopes(p domain.Provider, resolved []resolvedVenue) []venueScope {
	key := string(p)
	if len(resolved) == 0 {
		return []venueScope{{key: key}}
	}
	if p == domain.ProviderArXiv {
		return nil
	}

	switch p {
	case domain.ProviderIEEE, domain.ProviderScienceDirect, domain.ProviderSpringer, domain.ProviderOptica, domain.ProviderWOS:
		scopes := make([]venueScope, 0, len(resolved))
		for _, rv := range resolved {
			if p != domain.ProviderWOS && !venueHasPlatform(rv.Venue, platformForProvider(p)) {
				continue
			}
			venueKey := key + ":" + rv.Venue.ID
			if p == domain.ProviderOptica {
				// Print, electronic, and historical ISSNs resolve to the same journal code.
				scopes = append(scopes, venueScope{key: venueKey, issns: rv.ISSNs})
				continue
			}
			// These adapters accept one ISSN per request; preserve every selected journal.
			for _, issn := range rv.ISSNs {
				scopes = append(scopes, venueScope{key: venueKey + ":" + issn, issns: []string{issn}})
			}
		}
		return scopes
	case domain.ProviderCambridge, domain.ProviderHPLPB, domain.ProviderSciEngine, domain.ProviderOpticsJournal:
		matched := make([]resolvedVenue, 0, len(resolved))
		for _, rv := range resolved {
			if venueHasPlatform(rv.Venue, platformForProvider(p)) {
				matched = append(matched, rv)
			}
		}
		if len(matched) == 0 {
			return nil
		}
		return []venueScope{{key: key, issns: collectISSNs(matched)}}
	default:
		// Cross-publisher indexes support all selected journals in one request.
		return []venueScope{{key: key, issns: collectISSNs(resolved)}}
	}
}
