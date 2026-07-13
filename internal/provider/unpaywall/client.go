// Package unpaywall implements a typed Unpaywall DOI full-text adapter.
package unpaywall

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider/httpx"
)

// Client is an Unpaywall DOI full-text finder.
type Client struct {
	http  *httpx.Client
	email string
}

// New creates an Unpaywall client bound to baseURL.
// email is required by Unpaywall and must be a valid mailbox address.
func New(baseURL string, httpClient *http.Client, userAgent, email string) (*Client, error) {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "unpaywall email is required")
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr == nil || strings.TrimSpace(addr.Address) == "" {
		return nil, apperr.Wrap(apperr.CodeInvalidArgument, "invalid unpaywall email", err)
	}
	// Prefer the parsed bare address so display-name forms are normalized.
	normalizedEmail := strings.TrimSpace(addr.Address)

	httpClientX, err := httpx.New(baseURL, httpClient, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{
		http:  httpClientX,
		email: normalizedEmail,
	}, nil
}

// Name returns the Unpaywall provider identifier.
func (c *Client) Name() domain.Provider {
	return domain.ProviderUnpaywall
}

// FindFullText looks up OA full-text candidates for one DOI via Unpaywall v2.
func (c *Client) FindFullText(ctx context.Context, doi string) ([]domain.FullTextCandidate, error) {
	normalized, ok := domain.NormalizeDOI(doi)
	if !ok {
		return nil, apperr.New(apperr.CodeInvalidArgument, "invalid DOI")
	}

	query := url.Values{}
	query.Set("email", c.email)
	path := "/v2/" + url.PathEscape(normalized)
	httpReq, err := c.http.NewRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeProviderUnavailable, "unpaywall fulltext request", err)
	}

	var payload unpaywallResponse
	if err := c.http.DoJSON(httpReq, &payload); err != nil {
		return nil, mapTransportError(err, "unpaywall fulltext")
	}
	return mapCandidates(payload, time.Now().UTC()), nil
}

func mapTransportError(err error, op string) error {
	var statusErr *httpx.StatusError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return apperr.Wrap(apperr.CodeNotFound, op, err)
		case http.StatusTooManyRequests:
			return apperr.Wrap(apperr.CodeRateLimited, op, err)
		case http.StatusUnauthorized, http.StatusForbidden:
			return apperr.Wrap(apperr.CodeAuthRequired, op, err)
		default:
			return apperr.Wrap(apperr.CodeProviderUnavailable, op, err)
		}
	}
	return apperr.Wrap(apperr.CodeProviderUnavailable, op, err)
}
