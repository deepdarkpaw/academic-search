package venue

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"academic-search/internal/domain"
)

func projectVenuesPath(t *testing.T) string {
	t.Helper()
	// tests run with package dir as cwd; configs sits at module root.
	candidates := []string{
		filepath.Join("..", "..", "configs", "venues.yaml"),
		filepath.Join("configs", "venues.yaml"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Fatal("configs/venues.yaml not found")
	return ""
}

func TestLoadTargetVenues(t *testing.T) {
	reg, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	list := reg.List()
	if len(list) != 185 {
		t.Fatalf("expected 185 venues, got %d", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i-1].ID >= list[i].ID {
			t.Fatalf("List not sorted by ID: %q then %q", list[i-1].ID, list[i].ID)
		}
	}
	for _, v := range list {
		if !v.Target {
			t.Fatalf("venue %q target=false", v.ID)
		}
		if len(v.ISSNs) == 0 || v.Publisher == "" || len(v.Platforms) == 0 {
			t.Fatalf("venue %q missing required fields: %+v", v.ID, v)
		}
	}
}

func TestResolveAllISSNsAndAliases(t *testing.T) {
	reg, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	cases := []struct {
		query string
		id    string
	}{
		// Optics Letters ISSNs
		{"0146-9592", "optics-letters"},
		{"1539-4794", "optics-letters"},
		{"01469592", "optics-letters"},
		{"15394794", "optics-letters"},
		{"  Optics Letters ", "optics-letters"},
		{"optics letters", "optics-letters"},
		{"Opt. Lett.", "optics-letters"},
		{"OL", "optics-letters"},
		{"optics-letters", "optics-letters"},

		// Optics Express
		{"1094-4087", "optics-express"},
		{"10944087", "optics-express"},
		{"Opt. Express", "optics-express"},

		// Photonics Research
		{"2327-9125", "photonics-research"},
		{"Photon. Res.", "photonics-research"},

		// Applied Optics all ISSNs
		{"1559-128X", "applied-optics"},
		{"1559128X", "applied-optics"},
		{"1559128x", "applied-optics"},
		{"2155-3165", "applied-optics"},
		{"0003-6935", "applied-optics"},
		{"1539-4522", "applied-optics"},
		{"Appl. Opt.", "applied-optics"},

		// IEEE JQE
		{"0018-9197", "ieee-journal-of-quantum-electronics"},
		{"1558-1713", "ieee-journal-of-quantum-electronics"},
		{"IEEE JQE", "ieee-journal-of-quantum-electronics"},
		{"JQE", "ieee-journal-of-quantum-electronics"},

		// IEEE JSTQE
		{"1077-260X", "ieee-journal-of-selected-topics-in-quantum-electronics"},
		{"1077260X", "ieee-journal-of-selected-topics-in-quantum-electronics"},
		{"1558-4542", "ieee-journal-of-selected-topics-in-quantum-electronics"},
		{"JSTQE", "ieee-journal-of-selected-topics-in-quantum-electronics"},

		// IEEE PTL
		{"1041-1135", "ieee-photonics-technology-letters"},
		{"1941-0174", "ieee-photonics-technology-letters"},
		{"IEEE PTL", "ieee-photonics-technology-letters"},

		// IEEE Photonics Journal
		{"1943-0647", "ieee-photonics-journal"},
		{"1943-0655", "ieee-photonics-journal"},
		{"IEEE Photon. J.", "ieee-photonics-journal"},

		// HPLSE
		{"2095-4719", "high-power-laser-science-and-engineering"},
		{"2052-3289", "high-power-laser-science-and-engineering"},
		{"HPLSE", "high-power-laser-science-and-engineering"},

		// 中国激光
		{"0258-7025", "chinese-journal-of-lasers"},
		{"02587025", "chinese-journal-of-lasers"},
		{"中国激光", "chinese-journal-of-lasers"},
		{"Chinese Journal of Lasers", "chinese-journal-of-lasers"},
		{"Chin. J. Lasers", "chinese-journal-of-lasers"},
		{"CJL", "chinese-journal-of-lasers"},

		// 光学学报
		{"0253-2239", "acta-optica-sinica"},
		{"光学学报", "acta-optica-sinica"},
		{"Acta Optica Sinica", "acta-optica-sinica"},
		{"AOS", "acta-optica-sinica"},

		// 激光与光电子学进展
		{"1006-4125", "laser-and-optoelectronics-progress"},
		{"激光与光电子学进展", "laser-and-optoelectronics-progress"},
		{"Laser & Optoelectronics Progress", "laser-and-optoelectronics-progress"},
		{"LOP", "laser-and-optoelectronics-progress"},

		// 光子学报
		{"1004-4213", "acta-photonica-sinica"},
		{"光子学报", "acta-photonica-sinica"},
		{"Acta Photonica Sinica", "acta-photonica-sinica"},

		// 强激光与粒子束
		{"1001-4322", "high-power-laser-and-particle-beams"},
		{"强激光与粒子束", "high-power-laser-and-particle-beams"},
		{"High Power Laser and Particle Beams", "high-power-laser-and-particle-beams"},
		{"HPLPB", "high-power-laser-and-particle-beams"},

		// 红外与激光工程
		{"1007-2276", "infrared-and-laser-engineering"},
		{"2097-7670", "infrared-and-laser-engineering"},
		{"红外与激光工程", "infrared-and-laser-engineering"},
		{"Infrared and Laser Engineering", "infrared-and-laser-engineering"},
		{"IRLA", "infrared-and-laser-engineering"},

		// Engineering optics, additional Optica journals, and laser journals.
		{"Optical Engineering", "optical-engineering"},
		{"Opt. Eng.", "optical-engineering"},
		{"光学工程", "optical-engineering"},
		{"15602303", "optical-engineering"},
		{"Optica", "optica"},
		{"JOSA A", "josa-a"},
		{"0740-3232", "josa-a"},
		{"JOSA B", "josa-b"},
		{"1520-8540", "josa-b"},
		{"COL", "chinese-optics-letters"},
		{"中国光学快报", "chinese-optics-letters"},
		{"Optics and Laser Technology", "optics-and-laser-technology"},
		{"Optics & Lasers in Engineering", "optics-and-lasers-in-engineering"},
		{"Opt. Commun.", "optics-communications"},
		{"光学 精密工程", "optics-and-precision-engineering"},
		{"Optics and Precision Engineering", "optics-and-precision-engineering"},
		{"应用光学", "journal-of-applied-optics"},
		{"Journal of Applied Optics", "journal-of-applied-optics"},
	}

	for _, tc := range cases {
		got, ok := reg.Resolve(tc.query)
		if !ok {
			t.Fatalf("Resolve(%q) miss", tc.query)
		}
		if got.ID != tc.id {
			t.Fatalf("Resolve(%q)=%q, want %q", tc.query, got.ID, tc.id)
		}
	}
}

func TestEmbeddedCatalogMatchesSourceWithoutExternalFiles(t *testing.T) {
	configured, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	embedded, err := Load("")
	if err != nil {
		t.Fatalf("load embedded venues from an empty directory: %v", err)
	}
	if !reflect.DeepEqual(embedded.List(), configured.List()) {
		t.Fatal("embedded journal catalog differs from the source catalog")
	}
}

func TestNormalizeISSN(t *testing.T) {
	okCases := map[string]string{
		"0146-9592":   "0146-9592",
		"01469592":    "0146-9592",
		"1559-128X":   "1559-128X",
		"1559128x":    "1559-128X",
		" 1077-260X ": "1077-260X",
	}
	for in, want := range okCases {
		got, ok := NormalizeISSN(in)
		if !ok || got != want {
			t.Fatalf("NormalizeISSN(%q)=(%q,%v), want (%q,true)", in, got, ok, want)
		}
	}

	bad := []string{"", "0146-9593", "1559-128Y", "0146-959", "0146-95922", "ABCD-EFGH", "1234-5678"}
	for _, in := range bad {
		if got, ok := NormalizeISSN(in); ok {
			t.Fatalf("NormalizeISSN(%q) unexpectedly ok: %q", in, got)
		}
	}
}

func TestNewRejectsDuplicatesAndInvalid(t *testing.T) {
	base := domain.Venue{
		ID:        "a",
		Name:      "Alpha",
		ISSNs:     []string{"0146-9592"},
		Publisher: "P",
		Platforms: []string{"plat"},
		Target:    true,
	}

	t.Run("empty id", func(t *testing.T) {
		v := base
		v.ID = " "
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("empty name", func(t *testing.T) {
		v := base
		v.Name = ""
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("no issn", func(t *testing.T) {
		v := base
		v.ISSNs = nil
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("no publisher", func(t *testing.T) {
		v := base
		v.Publisher = ""
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("no platform", func(t *testing.T) {
		v := base
		v.Platforms = nil
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("invalid issn", func(t *testing.T) {
		v := base
		v.ISSNs = []string{"0146-9593"}
		if _, err := New([]domain.Venue{v}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("duplicate id", func(t *testing.T) {
		a := base
		b := base
		b.Name = "Beta"
		b.ISSNs = []string{"1094-4087"}
		if _, err := New([]domain.Venue{a, b}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("duplicate name", func(t *testing.T) {
		a := base
		b := base
		b.ID = "b"
		b.ISSNs = []string{"1094-4087"}
		b.Name = "alpha"
		if _, err := New([]domain.Venue{a, b}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("duplicate alias", func(t *testing.T) {
		a := base
		a.Aliases = []string{"Shared"}
		b := base
		b.ID = "b"
		b.Name = "Beta"
		b.ISSNs = []string{"1094-4087"}
		b.Aliases = []string{"shared"}
		if _, err := New([]domain.Venue{a, b}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("duplicate issn", func(t *testing.T) {
		a := base
		b := base
		b.ID = "b"
		b.Name = "Beta"
		b.ISSNs = []string{"01469592"}
		if _, err := New([]domain.Venue{a, b}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestListDefensiveCopyAndStableOrder(t *testing.T) {
	reg, err := New([]domain.Venue{
		{
			ID: "z-venue", Name: "Z", ISSNs: []string{"0146-9592"},
			Publisher: "P", Platforms: []string{"x"}, Target: true,
		},
		{
			ID: "a-venue", Name: "A", ISSNs: []string{"1094-4087"},
			Publisher: "P", Platforms: []string{"x"}, Target: true,
			Aliases: []string{"Alias A"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	list := reg.List()
	if len(list) != 2 || list[0].ID != "a-venue" || list[1].ID != "z-venue" {
		t.Fatalf("unexpected order: %+v", list)
	}

	list[0].Name = "mutated"
	list[0].Aliases[0] = "mutated-alias"
	list[0].ISSNs[0] = "0000-0000"
	list[0].Platforms[0] = "mutated-platform"

	again := reg.List()
	if again[0].Name != "A" || again[0].Aliases[0] != "Alias A" {
		t.Fatalf("List is not defensive: %+v", again[0])
	}
	if again[0].ISSNs[0] != "1094-4087" || again[0].Platforms[0] != "x" {
		t.Fatalf("List slice fields mutated: %+v", again[0])
	}

	got, ok := reg.Get("a-venue")
	if !ok {
		t.Fatal("Get miss")
	}
	got.Name = "x"
	got2, _ := reg.Get("a-venue")
	if got2.Name != "A" {
		t.Fatal("Get is not defensive")
	}
}

func TestLoadRejectsUnknownFieldsAndTrailingDocs(t *testing.T) {
	dir := t.TempDir()

	unknown := filepath.Join(dir, "unknown.yaml")
	if err := os.WriteFile(unknown, []byte("venues:\n  - id: a\n    name: A\n    issns: [\"0146-9592\"]\n    publisher: P\n    platforms: [x]\n    extra: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknown); err == nil {
		t.Fatal("expected unknown field error")
	}

	trailing := filepath.Join(dir, "trailing.yaml")
	content := "venues:\n  - id: a\n    name: A\n    issns: [\"0146-9592\"]\n    publisher: P\n    platforms: [x]\n    target: true\n---\nvenues: []\n"
	if err := os.WriteFile(trailing, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(trailing); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("expected trailing document error, got %v", err)
	}
}

func TestResolveNoFuzzy(t *testing.T) {
	reg, err := New([]domain.Venue{{
		ID: "optics-letters", Name: "Optics Letters",
		ISSNs: []string{"0146-9592"}, Publisher: "Optica", Platforms: []string{"optica"}, Target: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Resolve("Optics Letter"); ok {
		t.Fatal("fuzzy match should fail")
	}
	if _, ok := reg.Resolve("0146-9593"); ok {
		t.Fatal("invalid issn should fail")
	}
}

func TestAllConfiguredISSNsResolve(t *testing.T) {
	reg, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var total int
	for _, v := range reg.List() {
		for _, issn := range v.ISSNs {
			total++
			got, ok := reg.Resolve(issn)
			if !ok || got.ID != v.ID {
				t.Fatalf("issn %q resolve failed: ok=%v id=%q", issn, ok, got.ID)
			}
			compact := strings.ReplaceAll(issn, "-", "")
			got, ok = reg.Resolve(compact)
			if !ok || got.ID != v.ID {
				t.Fatalf("compact issn %q resolve failed", compact)
			}
		}
	}
	if total < 20 {
		t.Fatalf("expected multiple ISSN variants across configured venues, got %d", total)
	}
}

// Ensure clone independence without relying on reflect deep equality surprises.
func TestCloneVenueIndependent(t *testing.T) {
	v := domain.Venue{
		ID: "x", Name: "N", Aliases: []string{"a"}, ISSNs: []string{"0146-9592"},
		Publisher: "P", Platforms: []string{"p"}, Target: true,
	}
	c := cloneVenue(v)
	if !reflect.DeepEqual(v, c) {
		t.Fatalf("clone mismatch")
	}
	c.Aliases[0] = "b"
	if v.Aliases[0] != "a" {
		t.Fatal("alias not independent")
	}
}
