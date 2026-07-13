package domain

import (
	"reflect"
	"testing"
	"time"
)

func TestSameWork_DOIPriority(t *testing.T) {
	t.Parallel()

	a := Work{
		DOI:   "https://doi.org/10.1234/one",
		Title: "Same Title",
		Year:  2020,
		Authors: []Author{
			{Name: "Alice"},
		},
	}
	b := Work{
		DOI:   "10.1234/TWO",
		Title: "Same Title",
		Year:  2020,
		Authors: []Author{
			{Name: "Alice"},
		},
	}
	if SameWork(a, b) {
		t.Fatal("different valid DOIs must not match even with identical title/year/author")
	}

	c := Work{
		DOI:   "DOI:10.1234/one",
		Title: "Totally Different",
		Year:  1999,
		Authors: []Author{
			{Name: "Bob"},
		},
	}
	if !SameWork(a, c) {
		t.Fatal("equal normalized DOIs must match regardless of title")
	}
}

func TestSameWork_ExternalID(t *testing.T) {
	t.Parallel()

	a := Work{
		Title: "Alpha",
		Year:  2021,
		ExternalIDs: map[Provider]string{
			ProviderOpenAlex: "W123",
			ProviderArXiv:    "",
		},
	}
	b := Work{
		Title: "Beta",
		Year:  2010,
		ExternalIDs: map[Provider]string{
			ProviderOpenAlex: "W123",
		},
	}
	if !SameWork(a, b) {
		t.Fatal("shared non-empty external ID should match")
	}

	c := Work{
		Title: "Gamma",
		ExternalIDs: map[Provider]string{
			ProviderOpenAlex: "W999",
			ProviderArXiv:    "arXiv:1",
		},
	}
	if SameWork(a, c) {
		t.Fatal("different external IDs must not match")
	}
}

func TestSameWork_TitleYearAuthorConservative(t *testing.T) {
	t.Parallel()

	base := Work{
		Title: "Laser Physics: An Overview!",
		Year:  2018,
		Authors: []Author{
			{Name: "Zhang Wei"},
			{Name: "Li Ming"},
		},
	}
	same := Work{
		Title: "laser physics an overview",
		Year:  2018,
		Authors: []Author{
			{Given: "Zhang", Family: "Wei"},
		},
	}
	if !SameWork(base, same) {
		t.Fatal("normalized title+year+first author should match when both DOIs empty")
	}

	// Different year.
	diffYear := same
	diffYear.Year = 2019
	if SameWork(base, diffYear) {
		t.Fatal("year mismatch must reject")
	}

	// Zero year rejects.
	zeroYear := same
	zeroYear.Year = 0
	if SameWork(base, zeroYear) {
		t.Fatal("zero year must reject")
	}

	// First author mismatch.
	diffAuthor := same
	diffAuthor.Authors = []Author{{Name: "Other Person"}}
	if SameWork(base, diffAuthor) {
		t.Fatal("first author mismatch must reject")
	}

	// Empty first author rejects.
	emptyAuthor := same
	emptyAuthor.Authors = nil
	if SameWork(base, emptyAuthor) {
		t.Fatal("empty first author must reject")
	}

	// One side has valid DOI: title fallback must not apply.
	withDOI := same
	withDOI.DOI = "10.1234/unique"
	if SameWork(base, withDOI) {
		t.Fatal("title fallback must not apply when one side has valid DOI")
	}
}

func TestMergeWork_FieldQualityAndProvenance(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	t2 := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)

	primary := Work{
		ID:    "primary-id",
		DOI:   "https://doi.org/10.1234/ABC",
		Title: "Short",
		Authors: []Author{
			{Name: "A"},
		},
		Abstract:      "短",
		Year:          2020,
		VenueID:       "venue-a",
		CitationCount: 3,
		ExternalIDs: map[Provider]string{
			ProviderCrossref: "cr-1",
			ProviderOpenAlex: "oa-primary",
		},
		ProviderRecords: []ProviderRecord{
			{
				Provider:    ProviderCrossref,
				OriginalID:  "cr-1",
				SourceURL:   "https://crossref/cr-1",
				RetrievedAt: t1,
				Rights:      RightsStatus{Access: AccessOpenLicense},
			},
		},
		Provenance: map[string][]FieldSource{
			"title": {
				{Provider: ProviderCrossref, RecordID: "cr-1", SourceURL: "https://crossref/cr-1", RetrievedAt: t1},
			},
			"abstract": {
				{Provider: ProviderCrossref, RecordID: "cr-1", RetrievedAt: t1},
			},
		},
		FullTextCandidates: []FullTextCandidate{
			{
				Provider:       ProviderUnpaywall,
				URL:            "https://example.com/a.pdf",
				LandingPageURL: "https://example.com/a",
				Version:        VersionPublished,
				Rights:         RightsStatus{Access: AccessOpenLicense},
				Auth:           AuthNone,
				Confidence:     0.9,
			},
		},
	}

	incoming := Work{
		DOI:   "10.1234/abc",
		Title: "A Much Longer Informative Title",
		Authors: []Author{
			{Name: "A"},
			{Name: "B"},
			{Name: "C"},
		},
		Abstract:      "这是一个更长的摘要内容",
		Year:          2021, // must not overwrite non-zero primary year
		VenueID:       "venue-b",
		CitationCount: 10,
		ExternalIDs: map[Provider]string{
			ProviderOpenAlex: "oa-conflict", // conflict: keep primary
			ProviderArXiv:    "arXiv:123",
		},
		ProviderRecords: []ProviderRecord{
			{
				Provider:    ProviderCrossref,
				OriginalID:  "cr-1", // duplicate key
				SourceURL:   "https://crossref/cr-1-dup",
				RetrievedAt: t2,
			},
			{
				Provider:    ProviderOpenAlex,
				OriginalID:  "oa-conflict",
				SourceURL:   "https://openalex/oa",
				RetrievedAt: t2,
			},
		},
		Provenance: map[string][]FieldSource{
			"title": {
				{Provider: ProviderOpenAlex, RecordID: "oa-conflict", SourceURL: "https://openalex/oa", RetrievedAt: t2},
			},
			"authors": {
				{Provider: ProviderOpenAlex, RecordID: "oa-conflict", RetrievedAt: t2},
			},
			// abstract provenance retained even though primary abstract may lose;
			// incoming abstract wins by length, still both provenances for fields kept.
			"abstract": {
				{Provider: ProviderOpenAlex, RecordID: "oa-conflict", RetrievedAt: t2},
			},
			// field not selected from incoming values still keeps provenance
			"year": {
				{Provider: ProviderOpenAlex, RecordID: "oa-conflict", RetrievedAt: t2},
			},
		},
		FullTextCandidates: []FullTextCandidate{
			{
				Provider:       ProviderUnpaywall,
				URL:            "https://example.com/a.pdf",
				LandingPageURL: "https://example.com/a",
				Version:        VersionAccepted, // same key, deduped
			},
			{
				Provider:       ProviderArXiv,
				URL:            "https://arxiv.org/pdf/123",
				LandingPageURL: "https://arxiv.org/abs/123",
				Version:        VersionPreprint,
				Auth:           AuthNone,
				Confidence:     0.7,
			},
		},
	}

	// Mutate sources after merge setup to ensure deep copy.
	merged := MergeWork(primary, incoming)
	primary.Title = "MUTATED"
	primary.Authors[0].Name = "MUTATED"
	primary.ExternalIDs[ProviderCrossref] = "MUTATED"
	primary.ProviderRecords[0].OriginalID = "MUTATED"
	primary.FullTextCandidates[0].URL = "MUTATED"
	primary.Provenance["title"][0].RecordID = "MUTATED"
	incoming.Title = "MUTATED-IN"
	incoming.ExternalIDs[ProviderArXiv] = "MUTATED-IN"

	if merged.ID != "primary-id" {
		t.Fatalf("ID=%q", merged.ID)
	}
	if merged.DOI != "10.1234/abc" {
		t.Fatalf("DOI=%q", merged.DOI)
	}
	if merged.Title != "A Much Longer Informative Title" {
		t.Fatalf("Title=%q", merged.Title)
	}
	if len(merged.Authors) != 3 {
		t.Fatalf("authors len=%d", len(merged.Authors))
	}
	if merged.Abstract != "这是一个更长的摘要内容" {
		t.Fatalf("Abstract=%q", merged.Abstract)
	}
	if merged.Year != 2020 {
		t.Fatalf("Year=%d want primary non-zero", merged.Year)
	}
	if merged.VenueID != "venue-a" {
		t.Fatalf("VenueID=%q", merged.VenueID)
	}
	if merged.CitationCount != 10 {
		t.Fatalf("CitationCount=%d", merged.CitationCount)
	}
	if merged.ExternalIDs[ProviderOpenAlex] != "oa-primary" {
		t.Fatalf("OpenAlex ID conflict kept primary? got %q", merged.ExternalIDs[ProviderOpenAlex])
	}
	if merged.ExternalIDs[ProviderArXiv] != "arXiv:123" {
		t.Fatalf("ArXiv ID missing: %q", merged.ExternalIDs[ProviderArXiv])
	}
	if len(merged.ProviderRecords) != 2 {
		t.Fatalf("ProviderRecords len=%d want 2", len(merged.ProviderRecords))
	}
	if len(merged.FullTextCandidates) != 2 {
		t.Fatalf("FullTextCandidates len=%d want 2", len(merged.FullTextCandidates))
	}
	if len(merged.Provenance["title"]) != 2 {
		t.Fatalf("title provenance len=%d want 2", len(merged.Provenance["title"]))
	}
	if len(merged.Provenance["year"]) != 1 {
		t.Fatalf("year provenance must be retained even if year not overwritten; got %d", len(merged.Provenance["year"]))
	}
	if len(merged.Provenance["authors"]) != 1 {
		t.Fatalf("authors provenance len=%d", len(merged.Provenance["authors"]))
	}

	// Deep copy: mutations to inputs must not affect merged.
	if merged.Title == "MUTATED" || merged.Title == "MUTATED-IN" {
		t.Fatal("merged title mutated with inputs")
	}
	if merged.Authors[0].Name == "MUTATED" {
		t.Fatal("merged authors share storage with primary")
	}
	if merged.ExternalIDs[ProviderCrossref] == "MUTATED" {
		t.Fatal("merged external IDs share map with primary")
	}
	if merged.ProviderRecords[0].OriginalID == "MUTATED" {
		t.Fatal("merged provider records share storage with primary")
	}
	if merged.FullTextCandidates[0].URL == "MUTATED" {
		t.Fatal("merged candidates share storage with primary")
	}
	if merged.Provenance["title"][0].RecordID == "MUTATED" {
		t.Fatal("merged provenance shares storage with primary")
	}
}

func TestMergeWork_DOIConflictKeepsPrimary(t *testing.T) {
	t.Parallel()

	primary := Work{
		DOI:   "10.1234/one",
		Title: "One",
		Provenance: map[string][]FieldSource{
			"doi": {{Provider: ProviderCrossref, RecordID: "1", RetrievedAt: time.Unix(1, 0).UTC()}},
		},
		ProviderRecords: []ProviderRecord{
			{Provider: ProviderCrossref, OriginalID: "1"},
		},
	}
	incoming := Work{
		DOI:   "10.1234/two",
		Title: "Two Longer Title",
		Provenance: map[string][]FieldSource{
			"doi": {{Provider: ProviderOpenAlex, RecordID: "2", RetrievedAt: time.Unix(2, 0).UTC()}},
		},
		ProviderRecords: []ProviderRecord{
			{Provider: ProviderOpenAlex, OriginalID: "2"},
		},
	}
	merged := MergeWork(primary, incoming)
	if merged.DOI != "10.1234/one" {
		t.Fatalf("DOI=%q", merged.DOI)
	}
	if merged.Title != "Two Longer Title" {
		t.Fatalf("Title=%q", merged.Title)
	}
	if len(merged.ProviderRecords) != 2 {
		t.Fatalf("records=%d", len(merged.ProviderRecords))
	}
	if len(merged.Provenance["doi"]) != 2 {
		t.Fatalf("doi provenance=%d", len(merged.Provenance["doi"]))
	}
}

func TestMergeWork_GenerateDOIID(t *testing.T) {
	t.Parallel()

	merged := MergeWork(
		Work{DOI: "https://doi.org/10.1234/X"},
		Work{Title: "T"},
	)
	if merged.ID != "doi:10.1234/x" {
		t.Fatalf("ID=%q", merged.ID)
	}
}

func TestMergeWorks_FirstSeenOrderAndNoCrossDOIGroup(t *testing.T) {
	t.Parallel()

	works := []Work{
		{
			DOI:   "10.1234/a",
			Title: "A short",
			ExternalIDs: map[Provider]string{
				ProviderOpenAlex: "Wa",
			},
			CitationCount: 1,
		},
		{
			Title: "Independent Paper",
			Year:  2022,
			Authors: []Author{
				{Name: "Solo Author"},
			},
			CitationCount: 5,
		},
		{
			DOI:   "https://doi.org/10.1234/A",
			Title: "A much longer title for A",
			ExternalIDs: map[Provider]string{
				ProviderCrossref: "cr-a",
			},
			CitationCount: 9,
		},
		{
			DOI:   "10.1234/b",
			Title: "Independent Paper", // same title as second but different DOI -> separate
			Year:  2022,
			Authors: []Author{
				{Name: "Solo Author"},
			},
		},
		{
			Title: "Independent Paper",
			Year:  2022,
			Authors: []Author{
				{Name: "Solo Author"},
			},
			Abstract: "extra",
		},
	}

	out := MergeWorks(works)
	if len(out) != 3 {
		t.Fatalf("groups=%d want 3; %#v", len(out), out)
	}
	if out[0].DOI != "10.1234/a" {
		t.Fatalf("first group DOI=%q", out[0].DOI)
	}
	if out[0].Title != "A much longer title for A" {
		t.Fatalf("first group title=%q", out[0].Title)
	}
	if out[0].CitationCount != 9 {
		t.Fatalf("first group cites=%d", out[0].CitationCount)
	}
	if out[0].ExternalIDs[ProviderCrossref] != "cr-a" || out[0].ExternalIDs[ProviderOpenAlex] != "Wa" {
		t.Fatalf("external ids not merged: %#v", out[0].ExternalIDs)
	}
	if out[1].Title != "Independent Paper" || out[1].DOI != "" {
		t.Fatalf("second group unexpected: DOI=%q title=%q", out[1].DOI, out[1].Title)
	}
	if out[1].Abstract != "extra" {
		t.Fatalf("second group should absorb 5th work abstract, got %q", out[1].Abstract)
	}
	if out[2].DOI != "10.1234/b" {
		t.Fatalf("third group DOI=%q", out[2].DOI)
	}

	// Inputs unchanged / deep copies.
	if works[0].Title != "A short" {
		t.Fatal("input mutated")
	}
	if works[0].ExternalIDs[ProviderCrossref] != "" {
		t.Fatal("input external map mutated")
	}
}

func TestMergeWorks_Empty(t *testing.T) {
	t.Parallel()
	if got := MergeWorks(nil); got != nil {
		t.Fatalf("got %#v", got)
	}
	if got := MergeWorks([]Work{}); got != nil {
		t.Fatalf("got %#v", got)
	}
}

func TestMergeWork_DoesNotMutateInputMapsSlices(t *testing.T) {
	t.Parallel()

	primary := Work{
		Title: "P",
		Authors: []Author{
			{Name: "A"},
		},
		ExternalIDs: map[Provider]string{
			ProviderCrossref: "1",
		},
		ProviderRecords: []ProviderRecord{
			{Provider: ProviderCrossref, OriginalID: "1"},
		},
		Provenance: map[string][]FieldSource{
			"title": {{Provider: ProviderCrossref, RecordID: "1"}},
		},
		FullTextCandidates: []FullTextCandidate{
			{Provider: ProviderUnpaywall, URL: "u"},
		},
	}
	incoming := Work{
		Title: "Incoming Longer Title",
		Authors: []Author{
			{Name: "A"},
			{Name: "B"},
		},
		ExternalIDs: map[Provider]string{
			ProviderOpenAlex: "2",
		},
		ProviderRecords: []ProviderRecord{
			{Provider: ProviderOpenAlex, OriginalID: "2"},
		},
		Provenance: map[string][]FieldSource{
			"title": {{Provider: ProviderOpenAlex, RecordID: "2"}},
		},
		FullTextCandidates: []FullTextCandidate{
			{Provider: ProviderArXiv, URL: "v"},
		},
	}

	wantPrimaryExt := cloneStringMap(primary.ExternalIDs)
	wantIncomingExt := cloneStringMap(incoming.ExternalIDs)
	wantPrimaryAuthors := append([]Author(nil), primary.Authors...)
	wantIncomingAuthors := append([]Author(nil), incoming.Authors...)

	_ = MergeWork(primary, incoming)

	if !reflect.DeepEqual(primary.ExternalIDs, wantPrimaryExt) {
		t.Fatalf("primary ExternalIDs mutated: %#v", primary.ExternalIDs)
	}
	if !reflect.DeepEqual(incoming.ExternalIDs, wantIncomingExt) {
		t.Fatalf("incoming ExternalIDs mutated: %#v", incoming.ExternalIDs)
	}
	if !reflect.DeepEqual(primary.Authors, wantPrimaryAuthors) {
		t.Fatalf("primary Authors mutated")
	}
	if !reflect.DeepEqual(incoming.Authors, wantIncomingAuthors) {
		t.Fatalf("incoming Authors mutated")
	}
	if len(primary.ProviderRecords) != 1 || len(incoming.ProviderRecords) != 1 {
		t.Fatal("provider records length changed")
	}
	if len(primary.FullTextCandidates) != 1 || len(incoming.FullTextCandidates) != 1 {
		t.Fatal("candidates length changed")
	}
	if len(primary.Provenance["title"]) != 1 || len(incoming.Provenance["title"]) != 1 {
		t.Fatal("provenance length changed")
	}
}

func cloneStringMap(in map[Provider]string) map[Provider]string {
	if in == nil {
		return nil
	}
	out := make(map[Provider]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
