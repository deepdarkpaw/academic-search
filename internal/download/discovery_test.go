package download

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

func TestAnonymousDiscoveryAndDownload(t *testing.T) {
	pdf := fixturePDF()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected credentials")
		}
		switch r.URL.Path {
		case "/doi":
			http.Redirect(w, r, "/publisher/article", http.StatusFound)
		case "/publisher/article":
			_, _ = io.WriteString(w, `<html><meta name="citation_doi" content="10.1000/TEST"><meta name="citation_pdf_url" content="paper.pdf"></html>`)
		case "/publisher/paper.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(pdf)
		case "/missing-doi":
			_, _ = io.WriteString(w, `<html><meta name="citation_pdf_url" content="/publisher/paper.pdf"></html>`)
		case "/challenge":
			_, _ = io.WriteString(w, `<html>security verification</html>`)
		case "/login":
			_, _ = io.WriteString(w, `<html>sign in with username and password</html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	m := testManager(t, server.Client(), nil, NewPDFValidator(), 0)
	c := domain.FullTextCandidate{Provider: domain.ProviderCrossref, Auth: domain.AuthNone, LandingPageURL: server.URL + "/doi", Rights: domain.RightsStatus{Access: domain.AccessUnknown}}
	verified, err := m.ResolvePublicPDF(t.Context(), "10.1000/test", c)
	if err != nil || verified.URL != server.URL+"/publisher/paper.pdf" || verified.Rights.Access != domain.AccessFreeToRead || !verified.PDFVerified || verified.ResolvedArtifactKind() != domain.ArtifactPDF {
		t.Fatalf("discovery=%+v err=%v", verified, err)
	}
	if _, err := m.Download(t.Context(), "doi:10.1000/test", verified, "discovered.pdf", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ResolvePublicPDF(t.Context(), "10.1000/another", c); apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("accepted mismatched DOI: %v", err)
	}
	resolver := c
	resolver.Provider = domain.ProviderDOI
	resolver.LandingPageURL = server.URL + "/missing-doi"
	if _, err := m.ResolvePublicPDF(t.Context(), "10.1000/test", resolver); apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatalf("trusted an unconfirmed DOI redirect: %v", err)
	}
	resolver.LandingPageURL = server.URL + "/doi"
	if matched, err := m.ResolvePublicPDF(t.Context(), "10.1000/test", resolver); err != nil || !matched.PDFVerified {
		t.Fatalf("matching DOI not resolved: %+v %v", matched, err)
	}
	html := c
	html.ArtifactKind, html.URL, html.LandingPageURL = domain.ArtifactHTML, server.URL+"/doi", ""
	if matched, err := m.ResolvePublicPDF(t.Context(), "10.1000/test", html); err != nil || matched.URL != verified.URL {
		t.Fatalf("HTML landing page not resolved: %+v %v", matched, err)
	}
	c.URL = verified.URL
	if direct, err := m.ResolvePublicPDF(t.Context(), "10.1000/test", c); err != nil || direct.Rights.Access != domain.AccessFreeToRead {
		t.Fatalf("direct check=%+v err=%v", direct, err)
	}
	for path, code := range map[string]apperr.Code{"/login": apperr.CodeAuthRequired, "/challenge": apperr.CodeBrowserVerificationRequired} {
		c.URL = server.URL + path
		if _, err := m.ResolvePublicPDF(t.Context(), "", c); apperr.CodeOf(err) != code {
			t.Errorf("%s expected %s, got %v", path, code, err)
		}
	}
	c.Auth = domain.AuthCookie
	if _, err := m.ResolvePublicPDF(t.Context(), "", c); apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("accepted credentialed candidate: %v", err)
	}
}

func TestDiscoveryRejectsLocalTargets(t *testing.T) {
	m, err := New(Config{Root: t.TempDir(), Concurrency: 1, MaxBytes: 1 << 20}, nil, newMemRepo(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, target := range []string{"http://127.0.0.1/", "http://169.254.169.254/", "https://198.18.0.1/"} {
		if _, err := m.ResolvePublicPDF(t.Context(), "", candidate(target)); apperr.CodeOf(err) != apperr.CodePolicyDenied {
			t.Fatalf("target %s: %v", target, err)
		}
	}
}
