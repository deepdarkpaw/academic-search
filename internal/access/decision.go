// Package access evaluates full-text candidate rights and credential availability.
package access

import (
	"strings"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

// Credentials reports which auth mechanisms are available per provider.
// Presence of a true entry means that credential material is configured and usable.
type Credentials map[domain.Provider]map[domain.AuthRequirement]bool

// Has reports whether the required auth is available for provider.
// AuthNone is always available.
func (c Credentials) Has(provider domain.Provider, auth domain.AuthRequirement) bool {
	if auth == domain.AuthNone {
		return true
	}
	if c == nil {
		return false
	}
	byAuth, ok := c[provider]
	if !ok || byAuth == nil {
		return false
	}
	return byAuth[auth]
}

// Decision is the access policy result for a single candidate.
type Decision struct {
	Allowed bool
	Code    apperr.Code
	Reason  string
}

// Evaluate decides whether a full-text candidate may be fetched with the given credentials.
// Rights are never inferred from URL or provider; only the candidate's declared fields apply.
func Evaluate(candidate domain.FullTextCandidate, creds Credentials) Decision {
	if strings.TrimSpace(candidate.URL) == "" {
		return Decision{
			Allowed: false,
			Code:    apperr.CodePolicyDenied,
			Reason:  "candidate URL is empty",
		}
	}
	if candidate.Rights.Access == domain.AccessLandingPage {
		return Decision{
			Allowed: false,
			Code:    apperr.CodePolicyDenied,
			Reason:  "landing page is not a downloadable full-text resource",
		}
	}

	if candidate.ResolvedArtifactKind() != domain.ArtifactPDF && candidate.Rights.Access != domain.AccessLandingPage {
		return Decision{
			Allowed: false,
			Code:    apperr.CodePolicyDenied,
			Reason:  "candidate is not a PDF artifact",
		}
	}
	for _, auth := range candidate.EffectiveAuth() {
		if !creds.Has(candidate.Provider, auth) {
			return Decision{
				Allowed: false,
				Code:    apperr.CodeAuthRequired,
				Reason:  "required credentials are unavailable",
			}
		}
	}

	switch candidate.Rights.Access {
	case domain.AccessOpenLicense, domain.AccessFreeToRead:
		return Decision{Allowed: true}
	case domain.AccessOfficialAPI:
		// Auth requirement already satisfied above.
		return Decision{Allowed: true}
	case domain.AccessSubscription:
		// Subscription content requires non-none auth that is available.
		if candidate.Auth == domain.AuthNone {
			return Decision{
				Allowed: false,
				Code:    apperr.CodePolicyDenied,
				Reason:  "subscription access requires non-none credentials",
			}
		}
		return Decision{Allowed: true}
	case domain.AccessUnknown:
		return Decision{
			Allowed: false,
			Code:    apperr.CodePolicyDenied,
			Reason:  "access rights are unknown",
		}
	default:
		return Decision{
			Allowed: false,
			Code:    apperr.CodePolicyDenied,
			Reason:  "access category is not permitted",
		}
	}
}
