package app

import (
	"context"
	"slices"
	"testing"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

func TestRecheckDoesNotReuseFailedVerifiedURL(t *testing.T) {
	opts := baseOpts(t)
	old := domain.FullTextCandidate{Provider: domain.ProviderOpenAlex, URL: "https://publisher.test/old.pdf", Auth: domain.AuthNone, PDFVerified: true, Rights: domain.RightsStatus{Access: domain.AccessOpenLicense}}
	other := domain.FullTextCandidate{Provider: domain.ProviderDOAJ, LandingPageURL: "https://repo.test/record", Auth: domain.AuthNone, Rights: domain.RightsStatus{Access: domain.AccessFreeToRead}}
	opts.PDFResolver = pdfResolverFunc(func(_ context.Context, _ string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
		if c.URL == old.URL {
			return domain.FullTextCandidate{}, apperr.New(apperr.CodeNotPDF, "HTML response")
		}
		c.URL, c.PDFVerified, c.ArtifactKind = "https://repo.test/new.pdf", true, domain.ArtifactPDF
		return c, nil
	})
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	const id = "doi:10.1000/updated"
	s.registerCandidates(id, []domain.FullTextCandidate{old, other})
	out, err := s.FindFullText(t.Context(), domain.Work{ID: id}, true)
	if err != nil || len(out.Failures) != 1 || len(out.Candidates) == 0 || out.Candidates[0].URL != "https://repo.test/new.pdf" || s.isKnownCandidate(id, old) {
		t.Fatalf("stale verification: %+v %v", out, err)
	}
}

type pdfResolverFunc func(context.Context, string, domain.FullTextCandidate) (domain.FullTextCandidate, error)

func (f pdfResolverFunc) ResolvePublicPDF(ctx context.Context, doi string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
	return f(ctx, doi, c)
}

func TestMissingIndexRecordsUseOfficialDOIResolver(t *testing.T) {
	opts := baseOpts(t)
	opts.DOIResolvers = []provider.Detailer{&fakeDetailer{name: domain.ProviderCrossref}, &fakeDetailer{name: domain.ProviderOpenAlex}}
	const doi = "10.12465/issn.0253-4339.20251119001"
	opts.PDFResolver = pdfResolverFunc(func(_ context.Context, id string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
		if id != doi || c.LandingPageURL != "https://doi.org/"+doi || c.Provider != domain.ProviderDOI || c.URL != "" || c.RequiresCredentials() {
			t.Fatalf("unexpected DOI route: %s %+v", id, c)
		}
		c.URL, c.PDFVerified, c.ArtifactKind = "https://example.org/record.pdf", true, domain.ArtifactPDF
		c.Rights.Access = domain.AccessFreeToRead
		return c, nil
	})
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.FindFullText(t.Context(), domain.Work{DOI: doi}, false)
	if err != nil || len(out.Failures) != 2 || len(out.Candidates) == 0 || !out.Candidates[0].PDFVerified {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := s.DownloadBestPDF(t.Context(), doi, ""); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyPrefersReadableRepositoryCopyAndReportsPublisherFailure(t *testing.T) {
	const doi = "10.1000/public"
	const published = "https://pub.test/paper.pdf"
	const repository = "https://archive.test/record"
	const archivePDF = "https://archive.test/file.pdf"
	opts := baseOpts(t)
	var details int
	opts.DOIResolvers = []provider.Detailer{&fakeDetailer{name: domain.ProviderOpenAlex, fn: func(_ context.Context, id string) (domain.Work, error) {
		details++
		return domain.Work{DOI: id, FullTextCandidates: []domain.FullTextCandidate{
			{Provider: domain.ProviderOpenAlex, URL: published, Auth: domain.AuthNone, Version: domain.VersionPublished, Rights: domain.RightsStatus{Access: domain.AccessOpenLicense}},
			{Provider: domain.ProviderOpenAlex, LandingPageURL: repository, Auth: domain.AuthNone, Version: domain.VersionAccepted, Rights: domain.RightsStatus{Access: domain.AccessFreeToRead}},
		}}, nil
	}}}
	var probed []string
	opts.PDFResolver = pdfResolverFunc(func(_ context.Context, id string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
		if id != doi {
			t.Errorf("DOI = %s", id)
		}
		target := c.URL
		if target == "" {
			target = c.LandingPageURL
		}
		probed = append(probed, target)
		if target == published {
			return domain.FullTextCandidate{}, apperr.New(apperr.CodeUpstreamRejected, "secret")
		}
		c.URL, c.PDFVerified, c.ArtifactKind = archivePDF, true, domain.ArtifactPDF
		return c, nil
	})
	opts.Downloader = &fakeDownloader{fn: func(_ context.Context, id string, c domain.FullTextCandidate, _ string, _ access.Credentials) (domain.DownloadRecord, error) {
		if id != "doi:"+doi || c.URL != archivePDF || !c.PDFVerified {
			t.Errorf("wrong candidate: %s %+v", id, c)
		}
		return domain.DownloadRecord{Status: domain.DownloadCompleted}, nil
	}}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	work := domain.Work{ID: "doi:" + doi}
	first, err := s.FindFullText(t.Context(), work, false)
	if err != nil || len(first.Candidates) != 2 || len(probed) != 0 {
		t.Fatalf("initial lookup: %+v %v", first, err)
	}
	checked, err := s.FindFullText(t.Context(), work, true)
	if err != nil || details != 1 || len(checked.Failures) != 1 || checked.Failures[0].Code != apperr.CodeUpstreamRejected || !slices.Equal(probed, []string{published, repository}) {
		t.Fatalf("verified lookup: %+v %v %v", checked, probed, err)
	}
	if checked.Candidates[0].URL != archivePDF || !checked.Candidates[0].PDFVerified {
		t.Fatalf("unverified candidate came first: %+v", checked)
	}
	if _, err := s.DownloadBestPDF(t.Context(), checked.WorkID, ""); err != nil {
		t.Fatal(err)
	}
}
