package access_test

import (
	"testing"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func TestCredentialsHas(t *testing.T) {
	t.Parallel()
	var nilCreds access.Credentials
	if !nilCreds.Has(domain.ProviderIEEE, domain.AuthNone) {
		t.Fatal("AuthNone should always be true")
	}
	if nilCreds.Has(domain.ProviderIEEE, domain.AuthAPIKey) {
		t.Fatal("nil creds should lack API key")
	}

	creds := access.Credentials{
		domain.ProviderIEEE: {
			domain.AuthAPIKey: true,
			domain.AuthToken:  false,
		},
	}
	if !creds.Has(domain.ProviderIEEE, domain.AuthAPIKey) {
		t.Fatal("expected API key")
	}
	if creds.Has(domain.ProviderIEEE, domain.AuthToken) {
		t.Fatal("false entry is unavailable")
	}
	if creds.Has(domain.ProviderIEEE, domain.AuthCookie) {
		t.Fatal("missing entry is unavailable")
	}
	if creds.Has(domain.ProviderOptica, domain.AuthAPIKey) {
		t.Fatal("other provider unavailable")
	}
}

func TestEvaluateMatrix(t *testing.T) {
	t.Parallel()
	creds := access.Credentials{
		domain.ProviderIEEE: {
			domain.AuthAPIKey: true,
			domain.AuthCookie: true,
		},
	}

	cases := []struct {
		name    string
		c       domain.FullTextCandidate
		allowed bool
		code    apperr.Code
	}{
		{
			name: "empty url",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "",
				Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth:     domain.AuthNone,
			},
			allowed: false,
			code:    apperr.CodePolicyDenied,
		},
		{
			name: "landing page",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://example.com/paper",
				Rights:   domain.RightsStatus{Access: domain.AccessLandingPage},
				Auth:     domain.AuthNone,
			},
			allowed: false,
			code:    apperr.CodePolicyDenied,
		},
		{
			name: "open license",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderUnpaywall,
				URL:      "https://example.com/oa.pdf",
				Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth:     domain.AuthNone,
			},
			allowed: true,
		},
		{
			name: "free to read",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderArXiv,
				URL:      "https://arxiv.org/pdf/1",
				Rights:   domain.RightsStatus{Access: domain.AccessFreeToRead},
				Auth:     domain.AuthNone,
			},
			allowed: true,
		},
		{
			name: "official api with key",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://ieeexploreapi.ieee.org/x",
				Rights:   domain.RightsStatus{Access: domain.AccessOfficialAPI},
				Auth:     domain.AuthAPIKey,
			},
			allowed: true,
		},
		{
			name: "official api missing key",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://ieeexploreapi.ieee.org/x",
				Rights:   domain.RightsStatus{Access: domain.AccessOfficialAPI},
				Auth:     domain.AuthToken,
			},
			allowed: false,
			code:    apperr.CodeAuthRequired,
		},
		{
			name: "subscription with cookie",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://ieeexplore.ieee.org/stamp/stamp.jsp",
				Rights:   domain.RightsStatus{Access: domain.AccessSubscription},
				Auth:     domain.AuthCookie,
			},
			allowed: true,
		},
		{
			name: "subscription auth none",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://ieeexplore.ieee.org/stamp/stamp.jsp",
				Rights:   domain.RightsStatus{Access: domain.AccessSubscription},
				Auth:     domain.AuthNone,
			},
			allowed: false,
			code:    apperr.CodePolicyDenied,
		},
		{
			name: "subscription missing cookie",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderOptica,
				URL:      "https://opg.optica.org/pdf",
				Rights:   domain.RightsStatus{Access: domain.AccessSubscription},
				Auth:     domain.AuthCookie,
			},
			allowed: false,
			code:    apperr.CodeAuthRequired,
		},
		{
			name: "unknown denied",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderCrossref,
				URL:      "https://example.com/maybe.pdf",
				Rights:   domain.RightsStatus{Access: domain.AccessUnknown},
				Auth:     domain.AuthNone,
			},
			allowed: false,
			code:    apperr.CodePolicyDenied,
		},
		{
			name: "open license still needs declared auth when required",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderIEEE,
				URL:      "https://example.com/oa.pdf",
				Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth:     domain.AuthAPIKey,
			},
			allowed: true, // ieee has api key
		},
		{
			name: "open license auth missing",
			c: domain.FullTextCandidate{
				Provider: domain.ProviderOptica,
				URL:      "https://example.com/oa.pdf",
				Rights:   domain.RightsStatus{Access: domain.AccessOpenLicense},
				Auth:     domain.AuthAPIKey,
			},
			allowed: false,
			code:    apperr.CodeAuthRequired,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := access.Evaluate(tc.c, creds)
			if d.Allowed != tc.allowed {
				t.Fatalf("allowed=%v want %v reason=%q", d.Allowed, tc.allowed, d.Reason)
			}
			if !tc.allowed && d.Code != tc.code {
				t.Fatalf("code=%q want %q reason=%q", d.Code, tc.code, d.Reason)
			}
			if tc.allowed && d.Code != "" {
				t.Fatalf("allowed decision should leave code empty, got %q", d.Code)
			}
		})
	}
}

func TestEvaluateDoesNotInferFromURL(t *testing.T) {
	t.Parallel()
	// OA-looking URL with unknown rights stays denied.
	d := access.Evaluate(domain.FullTextCandidate{
		Provider: domain.ProviderUnpaywall,
		URL:      "https://arxiv.org/pdf/open-access.pdf",
		Rights:   domain.RightsStatus{Access: domain.AccessUnknown},
		Auth:     domain.AuthNone,
	}, nil)
	if d.Allowed || d.Code != apperr.CodePolicyDenied {
		t.Fatalf("must not infer rights from URL: %+v", d)
	}
}
