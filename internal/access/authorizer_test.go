package access

import (
	"context"
	"net/http"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func TestHTTPAuthorizer(t *testing.T) {
	authorizer := NewHTTPAuthorizer(map[domain.Provider]ProviderAuth{
		domain.ProviderIEEE: {
			APIKey:         "secret-key",
			APIKeyQueryKey: "apikey",
			Token:          "secret-token",
			Cookie:         "session=secret-cookie",
			AllowedHost:    "example.com",
		},
	})

	tests := []struct {
		auth  domain.AuthRequirement
		check func(*http.Request) bool
	}{
		{domain.AuthAPIKey, func(r *http.Request) bool { return r.URL.Query().Get("apikey") == "secret-key" }},
		{domain.AuthToken, func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer secret-token" }},
		{domain.AuthCookie, func(r *http.Request) bool { return r.Header.Get("Cookie") == "session=secret-cookie" }},
	}
	for _, test := range tests {
		request, _ := http.NewRequest(http.MethodGet, "https://example.com/file.pdf", nil)
		err := authorizer.Apply(context.Background(), domain.FullTextCandidate{Provider: domain.ProviderIEEE, Auth: test.auth}, request)
		if err != nil || !test.check(request) {
			t.Fatalf("auth=%q request=%#v err=%v", test.auth, request, err)
		}
	}

	request, _ := http.NewRequest(http.MethodGet, "https://example.com/file.pdf", nil)
	err := authorizer.Apply(context.Background(), domain.FullTextCandidate{Provider: domain.ProviderOpenAlex, Auth: domain.AuthAPIKey}, request)
	if apperr.CodeOf(err) != apperr.CodeAuthRequired {
		t.Fatalf("missing auth code=%q err=%v", apperr.CodeOf(err), err)
	}

	request, _ = http.NewRequest(http.MethodGet, "https://evil.example/file.pdf", nil)
	err = authorizer.Apply(context.Background(), domain.FullTextCandidate{Provider: domain.ProviderIEEE, Auth: domain.AuthAPIKey}, request)
	if apperr.CodeOf(err) != apperr.CodePolicyDenied || request.URL.Query().Get("apikey") != "" {
		t.Fatalf("cross-host key application code=%q url=%q", apperr.CodeOf(err), request.URL.String())
	}
}
