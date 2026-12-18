package optica

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/venue"
)

// Journal codes are published at https://opg.optica.org/search_data.cfm?type=journal.
func TestEveryConfiguredOpticaJournalHasOneSearchCode(t *testing.T) {
	reg, err := venue.Load(filepath.Join("..", "..", "..", "configs", "venues.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, v := range reg.List() {
		for _, platform := range v.Platforms {
			if platform != "optica" {
				continue
			}
			count++
			code, err := resolveJournalCode(v.ISSNs)
			if err != nil || code == "" {
				t.Fatalf("journal %s has no single search code: %q %v", v.ID, code, err)
			}
			if got := journalCodeFromResult(v.Name, ""); got != code {
				t.Errorf("%s: result code=%q, request code=%q", v.ID, got, code)
			}
			if got := venueIDForJournalCode(code); got != v.ID {
				t.Errorf("%s: mapped venue ID=%q", v.ID, got)
			}
		}
	}
	if count != 12 {
		t.Fatalf("Optica journals=%d, want 12", count)
	}
}

func TestUnknownJournalNeverBecomesUnfilteredOpticaSearch(t *testing.T) {
	for _, issns := range [][]string{{"0091-3286"}, {"0146-9592", "0091-3286"}, {"not-an-issn"}} {
		code, err := resolveJournalCode(issns)
		if code != "" || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
			t.Errorf("ISSNs=%v code=%q err=%v", issns, code, err)
		}
	}
}

func TestNewJournalSearchResultMapping(t *testing.T) {
	cases := []struct {
		name, path, code, id string
	}{
		{"Optica", "/optica/abstract.cfm?uri=optica-fixture", "optica", "optica"},
		{"JOSA A", "/josaa/abstract.cfm?uri=josaa-fixture", "josaa", "josa-a"},
		{"JOSA B", "https://opg.optica.org/josab/abstract.cfm?uri=josab-fixture", "josab", "josa-b"},
		{"Chinese Optics Letters", "/col/abstract.cfm?uri=col-fixture", "chinese-optics-letters", "chinese-optics-letters"},
		// The name must not match the shorter "Optics Letters" substring.
		{"Chinese Optics Letters", "", "chinese-optics-letters", "chinese-optics-letters"},
		{"Biomedical Optics Express", "", "biomedical-optics-express", "biomedical-optics-express"},
		{"", "/boe/abstract.cfm?uri=boe-fixture", "biomedical-optics-express", "biomedical-optics-express"},
		{"", "/ome/abstract.cfm?uri=ome-fixture", "optical-materials-express", "optical-materials-express"},
		{"", "/aop/abstract.cfm?uri=aop-fixture", "aop", "advances-in-optics-and-photonics"},
		{"", "/jlt/abstract.cfm?uri=jlt-fixture", "jlt", "journal-of-lightwave-technology"},
	}
	for _, tc := range cases {
		t.Run(tc.name+tc.path, func(t *testing.T) {
			work := mapWork(searchResultData{
				Name: tc.name, Path: tc.path, Title: "Optical journal fixture",
				DOI: "10.1364/fixture.1", ImgURI: "fixture-1", HasPDF: true, Access: "open",
			}, "https://opg.optica.org", time.Now().UTC())
			if work.VenueID != tc.id {
				t.Fatalf("venue=%q, want %q", work.VenueID, tc.id)
			}
			if len(work.FullTextCandidates) != 1 || !strings.Contains(work.FullTextCandidates[0].URL, "/"+tc.code+"/viewmedia.cfm?") {
				t.Fatalf("candidate mapped to wrong journal: %+v", work.FullTextCandidates)
			}
		})
	}
}
