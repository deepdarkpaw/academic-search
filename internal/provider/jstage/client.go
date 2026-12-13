// Package jstage searches J-STAGE's public Atom WebAPI, without scraping HTML.
package jstage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/provider/httpx"
	"academic-search/internal/venue"
)

// Client searches the official J-STAGE article index.
type Client struct{ http *httpx.Client }

func New(baseURL string, client *http.Client, userAgent string) (*Client, error) {
	h, err := httpx.New(baseURL, client, userAgent)
	if err != nil {
		return nil, err
	}
	return &Client{http: h}, nil
}

func (*Client) Name() domain.Provider { return domain.ProviderJStage }

func (c *Client) Search(ctx context.Context, in provider.SearchRequest) (provider.SearchPage, error) {
	if in.OpenAccessOnly {
		return provider.SearchPage{}, apperr.New(apperr.CodeUnsupportedFilter, "J-STAGE article search has no open-access filter")
	}
	start := 1
	if in.Cursor != "" {
		n, err := strconv.Atoi(in.Cursor)
		if err != nil || n < 1 || strconv.Itoa(n) != in.Cursor {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidCursor, "invalid J-STAGE offset")
		}
		start = n
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 25
	}
	query := url.Values{"service": {"3"}, "start": {strconv.Itoa(start)}, "count": {strconv.Itoa(min(limit, 100))}}
	text := strings.TrimSpace(in.Query)
	if text != "" {
		query.Set("text", text)
	}
	// J-STAGE accepts one author expression as a substring. Forward one
	// author and require all supplied author names in either script locally.
	authors := make([]string, 0, len(in.Authors))
	for _, a := range in.Authors {
		if a = strings.TrimSpace(a); a != "" {
			authors = append(authors, a)
		}
	}
	if len(authors) != 0 {
		query.Set("author", authors[0])
	}
	var issn string
	switch len(in.VenueISSNs) {
	case 0:
	case 1:
		var ok bool
		issn, ok = venue.NormalizeISSN(in.VenueISSNs[0])
		if !ok {
			return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "invalid J-STAGE ISSN")
		}
		query.Set("issn", issn)
	default:
		return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "J-STAGE requires one ISSN per request")
	}
	if in.FromYear > 0 {
		query.Set("pubyearfrom", strconv.Itoa(in.FromYear))
	}
	if in.ToYear > 0 {
		query.Set("pubyearto", strconv.Itoa(in.ToYear))
	}
	if text == "" && issn == "" && len(authors) == 0 {
		return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "a search term, journal or author is required")
	}

	req, err := c.http.NewRequest(ctx, http.MethodGet, "/searchapi/do", query)
	if err != nil {
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "create J-STAGE request", err)
	}
	var data feed
	if err := c.http.DoXML(req, &data); err != nil {
		var status *httpx.StatusError
		if errors.As(err, &status) && status.StatusCode == http.StatusTooManyRequests {
			return provider.SearchPage{}, apperr.New(apperr.CodeRateLimited, "J-STAGE rate limited the request")
		}
		return provider.SearchPage{}, apperr.Wrap(apperr.CodeProviderUnavailable, "J-STAGE search failed", err)
	}
	switch data.Result.Status {
	case "ERR_001": // WebAPI manual §5: no matching articles.
		return provider.SearchPage{}, nil
	case "ERR_003":
		return provider.SearchPage{}, apperr.New(apperr.CodeRateLimited, "J-STAGE concurrency limit")
	case "ERR_004", "ERR_005", "ERR_006", "ERR_007", "ERR_008", "ERR_012", "ERR_014":
		return provider.SearchPage{}, apperr.New(apperr.CodeInvalidArgument, "J-STAGE rejected the search parameters")
	case "0", "WARN_002":
	default:
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "J-STAGE search failed")
	}
	if (data.Total > 0 && (data.Start != start || len(data.Entries) == 0)) || data.Total < 0 {
		return provider.SearchPage{}, apperr.New(apperr.CodeProviderUnavailable, "J-STAGE returned an invalid search page")
	}
	page := provider.SearchPage{Total: data.Total, Scanned: len(data.Entries)}
	preferJapanese := strings.ContainsFunc(text, func(r rune) bool {
		return unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han)
	})
	now := time.Now().UTC()
	for _, record := range data.Entries {
		if !matchJournal(record, issn) || !matchAuthors(record, authors) {
			continue
		}
		if work := mapWork(record, preferJapanese, now); work.ID != "" {
			page.Works = append(page.Works, work)
		}
	}
	// WARN_002 flags more than 1,000 matches, not a terminal page. The
	// documented start parameter also works past the first 1,000 entries.
	if len(data.Entries) > 0 && int64(start)+int64(len(data.Entries))-1 < data.Total {
		page.NextCursor = strconv.Itoa(start + len(data.Entries))
	}
	return page, nil
}
