package unpaywall

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func TestNewValidatesEmailAndBaseURL(t *testing.T) {
	t.Parallel()

	if _, err := New("://bad", nil, "ua", "user@example.com"); err == nil {
		t.Fatal("expected invalid base URL error")
	}
	if _, err := New("https://api.unpaywall.org", nil, "ua", ""); err == nil {
		t.Fatal("expected empty email error")
	}
	if _, err := New("https://api.unpaywall.org", nil, "ua", "   "); err == nil {
		t.Fatal("expected whitespace email error")
	}
	if _, err := New("https://api.unpaywall.org", nil, "ua", "not-an-email"); err == nil {
		t.Fatal("expected invalid mailbox error")
	}

	client, err := New("https://api.unpaywall.org", nil, "ua", "  Name <user@example.com>  ")
	if err != nil {
		t.Fatal(err)
	}
	if client.email != "user@example.com" {
		t.Fatalf("email = %q", client.email)
	}
	if client.Name() != domain.ProviderUnpaywall {
		t.Fatalf("Name() = %q", client.Name())
	}
}

func TestFindFullTextBuildsPathEmailAndHonorsCancellation(t *testing.T) {
	t.Parallel()

	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"doi":"10.1000/xyz","is_oa":false,"oa_locations":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test", "bot@example.com")
	if err != nil {
		t.Fatal(err)
	}

	cands, err := client.FindFullText(context.Background(), "https://doi.org/10.1000/XYZ")
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Fatalf("expected empty candidates, got %#v", cands)
	}
	if got == nil {
		t.Fatal("request not captured")
	}
	if got.URL.Path != "/v2/10.1000/xyz" {
		t.Fatalf("path = %q", got.URL.Path)
	}
	if got.URL.Query().Get("email") != "bot@example.com" {
		t.Fatalf("email = %q", got.URL.Query().Get("email"))
	}
	if got.Header.Get("User-Agent") != "academic-search/test" {
		t.Fatalf("User-Agent = %q", got.Header.Get("User-Agent"))
	}

	// Context cancellation.
	cancelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer cancelServer.Close()
	cancelClient, err := New(cancelServer.URL, cancelServer.Client(), "", "bot@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = cancelClient.FindFullText(ctx, "10.1000/xyz")
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
		t.Fatalf("code = %q", apperr.CodeOf(err))
	}
}

func TestFindFullTextMapsBestOtherDedupeLandingOnlyRightsAndVersion(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"doi":       "10.1000/abc",
		"is_oa":     true,
		"oa_status": "gold",
		"best_oa_location": map[string]any{
			"url":                  "https://publisher.example/landing",
			"url_for_pdf":          "https://publisher.example/paper.pdf",
			"url_for_landing_page": "https://publisher.example/landing",
			"license":              "cc-by",
			"version":              "publishedVersion",
			"host_type":            "publisher",
			"is_best":              true,
			"evidence":             "open (via free pdf)",
			"endpoint_id":          "ep1",
			"pmh_id":               "pmh1",
		},
		"oa_locations": []any{
			// Duplicate of best by (pdf, landing); best must win.
			map[string]any{
				"url":                  "https://publisher.example/landing",
				"url_for_pdf":          "https://publisher.example/paper.pdf",
				"url_for_landing_page": "https://publisher.example/landing",
				"license":              "cc-by",
				"version":              "publishedVersion",
				"host_type":            "publisher",
				"is_best":              true,
				"evidence":             "duplicate should not overwrite best",
			},
			// Other PDF location without recognized license => free_to_read.
			map[string]any{
				"url":                  "https://repo.example/item",
				"url_for_pdf":          "https://repo.example/item.pdf",
				"url_for_landing_page": "https://repo.example/item",
				"license":              "publisher-specific",
				"version":              "acceptedVersion",
				"host_type":            "repository",
				"is_best":              false,
				"evidence":             "oa repository",
			},
			// Landing-only: generic url must not become PDF.
			map[string]any{
				"url":                  "https://landing-only.example/view",
				"url_for_pdf":          "",
				"url_for_landing_page": "",
				"license":              "",
				"version":              "submittedVersion",
				"host_type":            "repository",
				"is_best":              false,
				"evidence":             "landing only",
			},
			// Empty location is ignored.
			map[string]any{
				"url":         "",
				"url_for_pdf": "",
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "bot@example.com")
	if err != nil {
		t.Fatal(err)
	}
	cands, err := client.FindFullText(context.Background(), "10.1000/abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 3 {
		t.Fatalf("len(cands)=%d want 3: %#v", len(cands), cands)
	}

	best := cands[0]
	if best.URL != "https://publisher.example/paper.pdf" {
		t.Fatalf("best.URL = %q", best.URL)
	}
	if best.LandingPageURL != "https://publisher.example/landing" {
		t.Fatalf("best.LandingPageURL = %q", best.LandingPageURL)
	}
	if best.MIMEType != "application/pdf" {
		t.Fatalf("best.MIMEType = %q", best.MIMEType)
	}
	if best.Confidence != 0.95 {
		t.Fatalf("best.Confidence = %v", best.Confidence)
	}
	if best.Auth != domain.AuthNone {
		t.Fatalf("best.Auth = %q", best.Auth)
	}
	if best.Version != domain.VersionPublished {
		t.Fatalf("best.Version = %q", best.Version)
	}
	if best.Rights.Access != domain.AccessOpenLicense {
		t.Fatalf("best.Rights.Access = %q", best.Rights.Access)
	}
	if best.Rights.License != "cc-by" {
		t.Fatalf("best.Rights.License = %q", best.Rights.License)
	}
	if best.Rights.Evidence != "open (via free pdf)" {
		t.Fatalf("best.Rights.Evidence = %q", best.Rights.Evidence)
	}
	if best.Rights.VerifiedAt.IsZero() {
		t.Fatal("best.Rights.VerifiedAt is zero")
	}
	if best.Provider != domain.ProviderUnpaywall {
		t.Fatalf("best.Provider = %q", best.Provider)
	}

	other := cands[1]
	if other.URL != "https://repo.example/item.pdf" {
		t.Fatalf("other.URL = %q", other.URL)
	}
	if other.Confidence != 0.8 {
		t.Fatalf("other.Confidence = %v", other.Confidence)
	}
	if other.Version != domain.VersionAccepted {
		t.Fatalf("other.Version = %q", other.Version)
	}
	if other.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("other.Rights.Access = %q want free_to_read", other.Rights.Access)
	}
	if other.Rights.License != "publisher-specific" {
		t.Fatalf("other.Rights.License = %q", other.Rights.License)
	}

	landingOnly := cands[2]
	if landingOnly.URL != "" {
		t.Fatalf("landing-only URL must be empty, got %q", landingOnly.URL)
	}
	if landingOnly.MIMEType != "" {
		t.Fatalf("landing-only MIMEType must be empty, got %q", landingOnly.MIMEType)
	}
	if landingOnly.LandingPageURL != "https://landing-only.example/view" {
		t.Fatalf("landing-only LandingPageURL = %q", landingOnly.LandingPageURL)
	}
	if landingOnly.Version != domain.VersionPreprint {
		t.Fatalf("landing-only Version = %q", landingOnly.Version)
	}
	if landingOnly.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("landing-only Rights.Access = %q", landingOnly.Rights.Access)
	}
	if landingOnly.Rights.Evidence != "landing only" {
		t.Fatalf("landing-only Evidence = %q", landingOnly.Rights.Evidence)
	}
}

func TestFindFullTextInvalidDOIAndStatusMappings(t *testing.T) {
	t.Parallel()

	client, err := New("https://api.unpaywall.org", nil, "", "bot@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.FindFullText(context.Background(), "not-a-doi")
	if err == nil {
		t.Fatal("expected invalid DOI error")
	}
	if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("code = %q", apperr.CodeOf(err))
	}

	cases := []struct {
		name string
		code int
		want apperr.Code
	}{
		{"not_found", http.StatusNotFound, apperr.CodeNotFound},
		{"rate_limited", http.StatusTooManyRequests, apperr.CodeRateLimited},
		{"unauthorized", http.StatusUnauthorized, apperr.CodeAuthRequired},
		{"forbidden", http.StatusForbidden, apperr.CodeAuthRequired},
		{"server_error", http.StatusBadGateway, apperr.CodeProviderUnavailable},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(`{"message":"err"}`))
			}))
			defer server.Close()

			c, err := New(server.URL, server.Client(), "", "bot@example.com")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FindFullText(context.Background(), "10.1000/xyz")
			if err == nil {
				t.Fatal("expected error")
			}
			if apperr.CodeOf(err) != tc.want {
				t.Fatalf("code = %q want %q", apperr.CodeOf(err), tc.want)
			}
		})
	}
}

func TestFindFullTextMalformedAndTrailingJSON(t *testing.T) {
	t.Parallel()

	t.Run("malformed", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"doi":`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", "bot@example.com")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.FindFullText(context.Background(), "10.1000/xyz")
		if err == nil {
			t.Fatal("expected decode error")
		}
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q", apperr.CodeOf(err))
		}
		if !strings.Contains(err.Error(), "decode") && !strings.Contains(err.Error(), "provider_unavailable") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("trailing", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"doi":"10.1000/xyz","is_oa":false}{"extra":true}`))
		}))
		defer server.Close()
		client, err := New(server.URL, server.Client(), "", "bot@example.com")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.FindFullText(context.Background(), "10.1000/xyz")
		if err == nil {
			t.Fatal("expected trailing JSON error")
		}
		if apperr.CodeOf(err) != apperr.CodeProviderUnavailable {
			t.Fatalf("code = %q", apperr.CodeOf(err))
		}
	})
}

func TestFindFullTextEmptyWhenNotOA(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"doi":"10.1000/closed","is_oa":false,"oa_status":"closed","best_oa_location":null,"oa_locations":[]}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "", "bot@example.com")
	if err != nil {
		t.Fatal(err)
	}
	cands, err := client.FindFullText(context.Background(), "10.1000/closed")
	if err != nil {
		t.Fatal(err)
	}
	if cands != nil && len(cands) != 0 {
		t.Fatalf("expected empty result, got %#v", cands)
	}
}

func TestMapVersionAndRecognizedLicenses(t *testing.T) {
	t.Parallel()

	if mapVersion("published") != domain.VersionPublished {
		t.Fatal("published")
	}
	if mapVersion("accepted") != domain.VersionAccepted {
		t.Fatal("accepted")
	}
	if mapVersion("submitted") != domain.VersionPreprint {
		t.Fatal("submitted")
	}
	if mapVersion("other") != domain.VersionUnknown {
		t.Fatal("other")
	}

	if !isRecognizedOpenLicense("CC-BY-4.0") {
		t.Fatal("cc-by")
	}
	if !isRecognizedOpenLicense("https://creativecommons.org/licenses/by/4.0/") {
		t.Fatal("cc url")
	}
	if !isRecognizedOpenLicense("public-domain") {
		t.Fatal("public-domain")
	}
	if isRecognizedOpenLicense("publisher-specific") {
		t.Fatal("publisher-specific should not be open license")
	}
}
