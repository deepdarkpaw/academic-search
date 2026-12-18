package venue

import (
	"slices"
	"strings"
	"testing"

	"academic-search/internal/domain"
)

func TestCatalogJournalIdentities(t *testing.T) {
	reg, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range reg.List() {
		for _, key := range append([]string{v.Name, v.ID}, v.Aliases...) {
			if got, ok := reg.Resolve(key); !ok || got.ID != v.ID {
				t.Errorf("%q resolved to %q, want %q", key, got.ID, v.ID)
			}
		}
	}
	for _, tc := range []struct {
		key, issn, id string
		indexes       []string
	}{
		{"BOE", "2156-7085", "biomedical-optics-express", []string{"scie", "ei"}},
		{"JACS", "15205126", "journal-of-the-american-chemical-society", []string{"scie", "ei"}},
		{"PRL", "00319007", "physical-review-letters", []string{"scie", "ei"}},
		{"PRB", "1098-0121", "physical-review-b", []string{"scie", "ei"}},
		{"IEEE TAP", "0018-926x", "ieee-transactions-on-antennas-and-propagation", []string{"scie", "ei"}},
		{"Adv. Mater.", "09359648", "advanced-materials", []string{"scie", "ei"}},
		{"化学学报", "0567-7351", "acta-chimica-sinica", []string{"scie"}},
		{"化工学报", "0438-1157", "ciesc-journal", []string{"ei"}},
		{"复合材料学报", "1000-3851", "acta-materiae-compositae-sinica", []string{"ei"}},
		{"PIER B", "1937-6472", "progress-in-electromagnetics-research-b", []string{"ei"}},
		{"物理学报", "1000-3290", "acta-physica-sinica", []string{"scie", "ei"}},
		{"APS", "1004-4213", "acta-photonica-sinica", []string{"ei"}},
	} {
		for _, key := range []string{tc.key, tc.issn} {
			v, ok := reg.Resolve(key)
			if !ok || v.ID != tc.id || !slices.Equal(v.Indexes, tc.indexes) {
				t.Errorf("%s: got %q %v, want %q %v", key, v.ID, v.Indexes, tc.id, tc.indexes)
			}
		}
	}
}

func TestCatalogLookupIsNotPaperSearch(t *testing.T) {
	reg, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatal(err)
	}
	const query = "physical review"
	if _, ok := reg.Resolve(query); ok {
		t.Fatal("partial title selected a journal for paper search")
	}
	found := reg.Find(query)
	if len(found) < 3 || !slices.IsSortedFunc(found, func(a, b domain.Venue) int { return strings.Compare(a.ID, b.ID) }) {
		t.Fatalf("missing or unsorted titles: %v", found)
	}
	for _, key := range []string{"  prl ", "00319007", "1079-7114"} {
		found = reg.Find(key)
		if len(found) != 1 || found[0].ID != "physical-review-letters" {
			t.Fatalf("unexpected exact match for %s: %v", key, found)
		}
		found[0].Indexes[0] = "mutated"
		if got, _ := reg.Get(found[0].ID); got.Indexes[0] != "scie" {
			t.Fatal("lookup mutated the catalog")
		}
	}
	if got := reg.Find("not a journal"); got == nil || len(got) != 0 {
		t.Fatalf("no match should give an empty list: %v", got)
	}
}

func TestCatalogIndexValidation(t *testing.T) {
	v := domain.Venue{ID: "id", Name: "Example", ISSNs: []string{"0146-9592"}, Publisher: "Publisher", Platforms: []string{"publisher"}}
	for _, indexes := range [][]string{{"ieee"}, {"ei", " EI "}, {""}} {
		v.Indexes = indexes
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Errorf("accepted invalid journal indexes: %q", indexes)
		}
	}
}
