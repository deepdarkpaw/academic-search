package access_test

import (
	"reflect"
	"testing"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/domain"
)

func TestRankCandidatesOrderAndDeepCopy(t *testing.T) {
	t.Parallel()
	creds := access.Credentials{
		domain.ProviderIEEE: {domain.AuthAPIKey: true, domain.AuthCookie: true},
	}

	// Intentionally reverse of desired order.
	input := []domain.FullTextCandidate{
		{ // denied landing
			Provider:       domain.ProviderCrossref,
			URL:            "https://doi.org/10.1/x",
			LandingPageURL: "https://doi.org/10.1/x",
			Version:        domain.VersionPublished,
			Rights:         domain.RightsStatus{Access: domain.AccessLandingPage, VerifiedAt: time.Unix(1, 0)},
			Auth:           domain.AuthNone,
			Confidence:     0.9,
		},
		{ // denied unknown
			Provider:   domain.ProviderOpenAlex,
			URL:        "https://example.com/u.pdf",
			Version:    domain.VersionPublished,
			Rights:     domain.RightsStatus{Access: domain.AccessUnknown},
			Auth:       domain.AuthNone,
			Confidence: 0.5,
		},
		{ // allowed subscription
			Provider:   domain.ProviderIEEE,
			URL:        "https://ieeexplore.ieee.org/s.pdf",
			Version:    domain.VersionPublished,
			Rights:     domain.RightsStatus{Access: domain.AccessSubscription},
			Auth:       domain.AuthCookie,
			Confidence: 0.7,
		},
		{ // allowed free_to_read
			Provider:   domain.ProviderArXiv,
			URL:        "https://arxiv.org/pdf/1",
			Version:    domain.VersionPreprint,
			Rights:     domain.RightsStatus{Access: domain.AccessFreeToRead},
			Auth:       domain.AuthNone,
			Confidence: 0.8,
		},
		{ // allowed official_api
			Provider:   domain.ProviderIEEE,
			URL:        "https://ieeexploreapi.ieee.org/a",
			Version:    domain.VersionAccepted,
			Rights:     domain.RightsStatus{Access: domain.AccessOfficialAPI},
			Auth:       domain.AuthAPIKey,
			Confidence: 0.6,
		},
		{ // allowed open_license lower confidence
			Provider:   domain.ProviderUnpaywall,
			URL:        "https://example.com/oa-low.pdf",
			Version:    domain.VersionPublished,
			Rights:     domain.RightsStatus{Access: domain.AccessOpenLicense},
			Auth:       domain.AuthNone,
			Confidence: 0.4,
		},
		{ // allowed open_license higher confidence
			Provider:   domain.ProviderUnpaywall,
			URL:        "https://example.com/oa-high.pdf",
			Version:    domain.VersionPublished,
			Rights:     domain.RightsStatus{Access: domain.AccessOpenLicense},
			Auth:       domain.AuthNone,
			Confidence: 0.95,
		},
		{ // allowed open_license same confidence, later provider for tie
			Provider:   domain.ProviderOpenAlex,
			URL:        "https://example.com/oa-mid.pdf",
			Version:    domain.VersionPublished,
			Rights:     domain.RightsStatus{Access: domain.AccessOpenLicense},
			Auth:       domain.AuthNone,
			Confidence: 0.95,
		},
	}

	// Snapshot input for mutation checks.
	original := cloneSlice(input)

	ranked := access.RankCandidates(input, creds)
	if len(ranked) != len(input) {
		t.Fatalf("len=%d", len(ranked))
	}

	// Expected allowed order by access, version, confidence, provider/url.
	wantURLs := []string{
		"https://example.com/oa-high.pdf", // open_license conf 0.95 provider openalex? wait unpaywall vs openalex
		// open_license conf 0.95: openalex < unpaywall alphabetically? "openalex" < "unpaywall"
		// ProviderOpenAlex = "openalex", ProviderUnpaywall = "unpaywall"
		// So openalex first for same conf.
	}
	// Fix expectation: same conf 0.95 -> openalex before unpaywall
	wantURLs = []string{
		"https://example.com/oa-mid.pdf",    // open_license 0.95 openalex
		"https://example.com/oa-high.pdf",   // open_license 0.95 unpaywall
		"https://example.com/oa-low.pdf",    // open_license 0.4
		"https://ieeexploreapi.ieee.org/a",  // official_api
		"https://arxiv.org/pdf/1",           // free_to_read
		"https://ieeexplore.ieee.org/s.pdf", // subscription
		"https://example.com/u.pdf",         // unknown denied
		"https://doi.org/10.1/x",            // landing denied
	}

	gotURLs := make([]string, len(ranked))
	for i := range ranked {
		gotURLs[i] = ranked[i].URL
	}
	if !reflect.DeepEqual(gotURLs, wantURLs) {
		t.Fatalf("order mismatch\ngot:  %#v\nwant: %#v", gotURLs, wantURLs)
	}

	// Input not mutated.
	if !reflect.DeepEqual(input, original) {
		t.Fatal("input mutated")
	}

	// Deep independence: mutate ranked and original input remains.
	ranked[0].URL = "MUTATED"
	ranked[0].Rights.License = "MUTATED"
	if input[0].URL == "MUTATED" || original[0].URL == "MUTATED" {
		t.Fatal("mutation leaked to input")
	}
	// Ranked is independent of input references for Rights string fields too.
	input[6].URL = "MUTATED-INPUT"
	if ranked[1].URL == "MUTATED-INPUT" {
		t.Fatal("ranked still shares input mutation for strings (unexpected for string copy)")
	}
}

func TestRankCandidatesStableAndNil(t *testing.T) {
	t.Parallel()
	if got := access.RankCandidates(nil, nil); got != nil {
		t.Fatalf("nil in => nil out, got %#v", got)
	}

	// Equal keys keep input relative order (stable).
	cands := []domain.FullTextCandidate{
		{
			Provider:   domain.ProviderArXiv,
			URL:        "https://a.example/1.pdf",
			Version:    domain.VersionPreprint,
			Rights:     domain.RightsStatus{Access: domain.AccessFreeToRead},
			Auth:       domain.AuthNone,
			Confidence: 0.5,
			MIMEType:   "first",
		},
		{
			Provider:   domain.ProviderArXiv,
			URL:        "https://a.example/1.pdf",
			Version:    domain.VersionPreprint,
			Rights:     domain.RightsStatus{Access: domain.AccessFreeToRead},
			Auth:       domain.AuthNone,
			Confidence: 0.5,
			MIMEType:   "second",
		},
	}
	ranked := access.RankCandidates(cands, nil)
	if ranked[0].MIMEType != "first" || ranked[1].MIMEType != "second" {
		t.Fatalf("stable order broken: %q %q", ranked[0].MIMEType, ranked[1].MIMEType)
	}
}

func TestRankCandidatesDeterministic(t *testing.T) {
	t.Parallel()
	creds := access.Credentials{domain.ProviderIEEE: {domain.AuthAPIKey: true}}
	cands := []domain.FullTextCandidate{
		{
			Provider: domain.ProviderIEEE, URL: "https://b", Version: domain.VersionPublished,
			Rights: domain.RightsStatus{Access: domain.AccessOfficialAPI}, Auth: domain.AuthAPIKey, Confidence: 0.5,
		},
		{
			Provider: domain.ProviderUnpaywall, URL: "https://a", Version: domain.VersionPublished,
			Rights: domain.RightsStatus{Access: domain.AccessOpenLicense}, Auth: domain.AuthNone, Confidence: 0.5,
		},
		{
			Provider: domain.ProviderArXiv, URL: "https://c", Version: domain.VersionPreprint,
			Rights: domain.RightsStatus{Access: domain.AccessFreeToRead}, Auth: domain.AuthNone, Confidence: 0.5,
		},
	}
	a := access.RankCandidates(cands, creds)
	b := access.RankCandidates(cands, creds)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("non-deterministic ranking")
	}
}

func cloneSlice(in []domain.FullTextCandidate) []domain.FullTextCandidate {
	out := make([]domain.FullTextCandidate, len(in))
	copy(out, in)
	return out
}
