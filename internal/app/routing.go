package app

import (
	"strings"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/venue"
)

// resolveWorkVenue turns provider metadata into a catalog ID before merging.
func (s *Service) resolveWorkVenue(work *domain.Work) {
	if work.VenueID == "" {
		for _, raw := range work.VenueISSNs {
			issn, valid := venue.NormalizeISSN(raw)
			if !valid {
				continue
			}
			if v, ok := s.venues.Resolve(issn); ok {
				work.VenueID = v.ID
				break
			}
			if work.VenueID == "" {
				work.VenueID = issn
			}
		}
		// A publication title must not override a valid, uncatalogued ISSN.
		if work.VenueID == "" && work.VenueName != "" {
			if v, ok := s.venues.Resolve(work.VenueName); ok {
				work.VenueID = v.ID
			}
		}
	}
	work.VenueISSNs = nil
	work.VenueName = ""
}

func coverageNotes(journals []resolvedVenue) []CoverageNote {
	var notes []CoverageNote
	for _, rv := range journals {
		if v := rv.Venue; v.CoverageNote != "" {
			notes = append(notes, CoverageNote{VenueID: v.ID, Message: v.CoverageNote, Homepage: v.Homepage})
		}
	}
	return notes
}

// venueScope is one upstream journal filter with its independent paging key.
type venueScope struct {
	key   string
	issns []string
}

func (s *Service) resolveSearchVenues(values []string) ([]resolvedVenue, error) {
	resolved := make([]resolvedVenue, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	add := func(v domain.Venue) {
		if _, exists := seen[v.ID]; !exists {
			seen[v.ID] = struct{}{}
			resolved = append(resolved, resolvedVenue{Venue: v, ISSNs: v.ISSNs})
		}
	}
	for _, raw := range values {
		if group, ok := strings.CutPrefix(raw, "group:"); ok {
			found := false
			for _, v := range s.venues.List() {
				if v.Group != "" && strings.EqualFold(v.Group, strings.TrimSpace(group)) {
					add(v)
					found = true
				}
			}
			if !found {
				return nil, apperr.New(apperr.CodeInvalidArgument, "unknown venue group")
			}
			continue
		}
		v, ok := s.venues.Resolve(raw)
		if !ok {
			// Registry aliases are conveniences, not an allowlist of journals.
			// A standalone valid ISSN is routable through general index APIs.
			issn, valid := venue.NormalizeISSN(raw)
			if !valid {
				return nil, apperr.New(apperr.CodeInvalidArgument, "unknown venue; use a catalog title or valid ISSN")
			}
			v = domain.Venue{ID: issn, ISSNs: []string{issn}}
		}
		add(v)
	}
	if len(collectISSNs(resolved)) > 100 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "select at most 100 distinct ISSNs per query")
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
	case domain.ProviderJStage:
		// The J-STAGE API accepts one ISSN and resolves both formats of the
		// same title. Query it once per journal, not once per print/e-ISSN.
		var scopes []venueScope
		for _, rv := range resolved {
			if len(rv.ISSNs) > 0 && (venueHasPlatform(rv.Venue, "jstage") || len(rv.Venue.Platforms) == 0) {
				scopes = append(scopes, venueScope{key: key + ":" + rv.Venue.ID, issns: rv.ISSNs[:1]})
			}
		}
		return scopes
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
