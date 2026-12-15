package download

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider/htmlx"
)

const pdfAccept = "application/pdf,application/octet-stream;q=0.9,*/*;q=0.8"

// ResolvePublicPDF checks a provider-supplied location without authorization.
// A successful anonymous PDF response is evidence of readability, not a license.
// Follow at most one explicit, article-level PDF reference, never arbitrary links.
func (m *Manager) ResolvePublicPDF(ctx context.Context, doi string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
	if c.RequiresCredentials() || c.Rights.Access == domain.AccessSubscription || c.Rights.Access == domain.AccessOfficialAPI {
		return domain.FullTextCandidate{}, apperr.New(apperr.CodePolicyDenied, "not an anonymous location")
	}
	target := c.URL
	switch c.ResolvedArtifactKind() {
	case domain.ArtifactLanding, domain.ArtifactHTML:
		if c.LandingPageURL != "" {
			target = c.LandingPageURL
		}
	case domain.ArtifactPDF:
	default:
		return domain.FullTextCandidate{}, apperr.New(apperr.CodeNotPDF, "not a PDF or landing page")
	}
	for step := 0; step < 2; step++ {
		link, err := m.probeLocation(ctx, doi, c.Provider, target, step == 0)
		if err != nil {
			return domain.FullTextCandidate{}, err
		}
		if link == "" {
			// Keep the stable entry URL, not a potentially signed redirect target.
			c.URL, c.ArtifactKind, c.MIMEType = target, domain.ArtifactPDF, "application/pdf"
			c.PDFVerified = true
			if c.Rights.Access != domain.AccessOpenLicense {
				c.Rights.Access = domain.AccessFreeToRead
			}
			c.Rights.VerifiedAt = time.Now().UTC()
			c.Rights.Evidence = "anonymous GET returned PDF header"
			return c, nil
		}
		if link == target {
			break
		}
		target = link
	}
	return domain.FullTextCandidate{}, apperr.New(apperr.CodeNotPDF, "no verified PDF")
}

// probeLocation returns an empty link only for an actual PDF prefix. The
// downloader still verifies the complete file before it is made available.
func (m *Manager) probeLocation(ctx context.Context, doi string, source domain.Provider, target string, allowHTML bool) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", apperr.New(apperr.CodeInvalidArgument, "invalid location")
	}
	if err := m.network.validateURL(ctx, req.URL); err != nil {
		return "", err
	}
	if err := m.waitLimiter(ctx, source); err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", m.userAgent)
	req.Header.Set("Accept", pdfAccept)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := m.client.Do(req)
	if err != nil {
		if apperr.CodeOf(err) != apperr.CodeInternal {
			return "", err
		}
		return "", apperr.Wrap(apperr.CodeProviderUnavailable, "anonymous PDF probe", err)
	}
	defer resp.Body.Close()
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", apperr.Wrap(apperr.CodeProviderUnavailable, "read response prefix", err)
	}
	contentType := resp.Header.Get("Content-Type")
	if resp.StatusCode == http.StatusOK && hasPDFMagic(prefix) {
		// Use the same HTML and declared-size checks as the download.
		if err := classifyHTTPError(resp.StatusCode, contentType, prefix); err != nil {
			return "", err
		}
		return "", m.checkDeclaredLength(resp, 0)
	}
	if resp.StatusCode != http.StatusOK || !allowHTML || !(looksLikeHTML(prefix) || strings.Contains(strings.ToLower(contentType), "text/html")) {
		if err := classifyHTTPError(resp.StatusCode, contentType, prefix); err != nil {
			return "", err
		}
		return "", apperr.New(apperr.CodeNotPDF, "expected PDF header")
	}
	if strings.EqualFold(resp.Request.URL.Hostname(), "validate.perfdrive.com") || looksLikeBrowserVerification(strings.ToLower(string(prefix))) || htmlx.IsChallengePage(prefix) {
		return "", apperr.New(apperr.CodeBrowserVerificationRequired, "publisher challenge")
	}
	body, err := htmlx.ReadBounded(io.MultiReader(bytes.NewReader(prefix), resp.Body), 2<<20)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeProviderUnavailable, "read landing page", err)
	}
	link, err := articlePDFLink(body, resp.Request.URL.String(), doi, source == domain.ProviderDOI)
	if errors.Is(err, errNoLink) {
		if reason := classifyHTTPError(resp.StatusCode, contentType, prefix); reason != nil && apperr.CodeOf(reason) != apperr.CodeNotPDF {
			return "", reason
		}
		return "", apperr.New(apperr.CodeNotFound, "no article PDF link")
	}
	return link, err
}

var errNoLink = errors.New("no article PDF link")

func articlePDFLink(body []byte, base, doi string, requireMatch bool) (string, error) {
	doc, err := htmlx.ParseDocument(body)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeProviderUnavailable, "parse landing page", err)
	}
	meta := htmlx.DocumentMetadata(doc)
	if doi != "" {
		var actual string
		for _, field := range []string{"citation_doi", "prism.doi", "dc.identifier"} {
			if value, ok := domain.NormalizeDOI(meta.First(field)); ok {
				actual = value
				break
			}
		}
		if (requireMatch || actual != "") && actual != doi {
			return "", apperr.New(apperr.CodeNotFound, "landing page does not confirm the requested DOI")
		}
	}
	ref := meta.First("citation_pdf_url")
	if ref == "" {
		ref, _ = doc.Find(`link[rel~="alternate"][type="application/pdf"], a[data-article-pdf], a[data-track-action="download pdf"]`).First().Attr("href")
	}
	if strings.TrimSpace(ref) == "" {
		return "", errNoLink
	}
	resolved, err := htmlx.ResolveURL(base, ref)
	if err != nil {
		return "", apperr.New(apperr.CodePolicyDenied, "invalid article PDF URL")
	}
	return resolved, nil
}
