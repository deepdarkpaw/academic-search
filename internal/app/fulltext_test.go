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

type pdfResolverFunc func(context.Context, string, domain.FullTextCandidate) (domain.FullTextCandidate, error)

func (f pdfResolverFunc) ResolvePublicPDF(ctx context.Context, doi string, c domain.FullTextCandidate) (domain.FullTextCandidate, error) {
	return f(ctx, doi, c)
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
