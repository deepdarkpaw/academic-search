package access

import (
	"context"
	"net/http"
	"strings"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// ProviderAuth contains in-memory credential material resolved from keyring references.
type ProviderAuth struct {
	APIKey            string
	APIKeyQueryKey    string
	APIKeyHeader      string
	Token             string
	Cookie            string
	InstitutionToken  string
	AllowedHost       string // backwards-compatible fallback for all auth kinds
	APIKeyHost        string
	TokenHost         string
	CookieHost        string
	InstitutionHost   string
}

// HTTPAuthorizer applies provider credentials without exposing them in URLs stored by the app.
type HTTPAuthorizer struct {
	providers map[domain.Provider]ProviderAuth
}

// NewHTTPAuthorizer creates an immutable credential applicator.
func NewHTTPAuthorizer(providers map[domain.Provider]ProviderAuth) *HTTPAuthorizer {
	copyMap := make(map[domain.Provider]ProviderAuth, len(providers))
	for provider, auth := range providers {
		copyMap[provider] = auth
	}
	return &HTTPAuthorizer{providers: copyMap}
}

// Apply adds the authentication required by candidate to request.
func (a *HTTPAuthorizer) Apply(ctx context.Context, candidate domain.FullTextCandidate, request *http.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || request == nil || request.URL == nil {
		return apperr.New(apperr.CodeAuthRequired, "download credentials are unavailable")
	}
	auth, ok := a.providers[candidate.Provider]
	if !ok {
		return apperr.New(apperr.CodeAuthRequired, "download credentials are unavailable")
	}
	for _, req := range candidate.EffectiveAuth() {
		if err := applyOneAuth(request, auth, req); err != nil {
			return err
		}
	}
	return nil
}

func applyOneAuth(request *http.Request, auth ProviderAuth, req domain.AuthRequirement) error {
	switch req {
	case domain.AuthNone:
		return nil
	case domain.AuthAPIKey:
		if auth.APIKey == "" {
			return apperr.New(apperr.CodeAuthRequired, "API key is unavailable")
		}
		if !requestHostMatches(request, firstNonEmptyHost(auth.APIKeyHost, auth.AllowedHost)) {
			return apperr.New(apperr.CodePolicyDenied, "API key host is not allowed")
		}
		if header := strings.TrimSpace(auth.APIKeyHeader); header != "" {
			request.Header.Set(header, auth.APIKey)
			return nil
		}
		key := strings.TrimSpace(auth.APIKeyQueryKey)
		if key == "" {
			key = "apikey"
		}
		query := request.URL.Query()
		query.Set(key, auth.APIKey)
		request.URL.RawQuery = query.Encode()
		return nil
	case domain.AuthToken:
		if auth.Token == "" {
			return apperr.New(apperr.CodeAuthRequired, "token is unavailable")
		}
		if !requestHostMatches(request, firstNonEmptyHost(auth.TokenHost, auth.AllowedHost)) {
			return apperr.New(apperr.CodePolicyDenied, "token host is not allowed")
		}
		request.Header.Set("Authorization", "Bearer "+auth.Token)
		return nil
	case domain.AuthCookie:
		if auth.Cookie == "" {
			return apperr.New(apperr.CodeAuthRequired, "cookie is unavailable")
		}
		return ApplyCookieHeader(request, auth.Cookie, firstNonEmptyHost(auth.CookieHost, auth.AllowedHost))
	case domain.AuthInstitutionToken:
		if auth.InstitutionToken == "" {
			return apperr.New(apperr.CodeAuthRequired, "institution token is unavailable")
		}
		if !requestHostMatches(request, firstNonEmptyHost(auth.InstitutionHost, auth.AllowedHost)) {
			return apperr.New(apperr.CodePolicyDenied, "institution token host is not allowed")
		}
		request.Header.Set("X-ELS-Insttoken", auth.InstitutionToken)
		return nil
	default:
		return apperr.New(apperr.CodeAuthRequired, "unsupported authentication requirement")
	}
}

func firstNonEmptyHost(hosts ...string) string {
	for _, host := range hosts {
		if host = strings.TrimSpace(host); host != "" {
			return host
		}
	}
	return ""
}

func requestHostMatches(request *http.Request, allowedHost string) bool {
	if request == nil || request.URL == nil || request.URL.User != nil || strings.TrimSpace(allowedHost) == "" {
		return false
	}
	return strings.EqualFold(request.URL.Host, strings.TrimSpace(allowedHost))
}
