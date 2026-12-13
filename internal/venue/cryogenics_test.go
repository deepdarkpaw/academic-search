package venue

import "testing"

func TestCryogenicsTitlesAreDistinct(t *testing.T) {
	r, err := Load(projectVenuesPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for key, name := range map[string]string{
		"Cryogenics": "Cryogenics", "10006516": "低温工程", "1000-3258": "低温物理学报", "low temperature physical letters": "低温物理学报",
		"JLTP": "Journal of Low Temperature Physics", "1090-6517": "Low Temperature Physics", "SUST": "Superconductor Science and Technology",
		"IEEE TAS": "IEEE Transactions on Applied Superconductivity", "IJR": "International Journal of Refrigeration", "2097-650x": "制冷学报",
		"Cryogenics & Superconductivity": "低温与超导", "TEION KOGAKU": "低温工学", "Trans. JSRAE": "日本冷凍空調学会論文集",
	} {
		v, ok := r.Resolve(key)
		if !ok || v.Name != name || v.Group != "cryogenics" || v.Homepage == "" {
			t.Errorf("%s -> %+v, want %s", key, v, name)
		}
	}
}
