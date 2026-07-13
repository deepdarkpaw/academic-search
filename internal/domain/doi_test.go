package domain

import "testing"

func TestNormalizeDOI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{name: "bare", raw: "10.1234/ABC.DEF", want: "10.1234/abc.def", wantOK: true},
		{name: "doi prefix case", raw: "DOI:10.1234/xyz", want: "10.1234/xyz", wantOK: true},
		{name: "https doi.org", raw: "https://doi.org/10.1234/foo", want: "10.1234/foo", wantOK: true},
		{name: "http dx.doi.org", raw: "http://dx.doi.org/10.1234/bar", want: "10.1234/bar", wantOK: true},
		{name: "HTTPS DOI.ORG mixed", raw: "HTTPS://DOI.ORG/10.1234/MiXeD", want: "10.1234/mixed", wantOK: true},
		{name: "percent decode", raw: "10.1234/foo%2Fbar", want: "10.1234/foo/bar", wantOK: true},
		{name: "plus preserved", raw: "10.1234/foo+bar", want: "10.1234/foo+bar", wantOK: true},
		{name: "percent space rejected", raw: "10.1234/foo%20bar", wantOK: false},
		{name: "trim spaces", raw: "  10.1234/abc  ", want: "10.1234/abc", wantOK: true},
		{name: "trailing period", raw: "10.1234/abc.", want: "10.1234/abc", wantOK: true},
		{name: "trailing comma semicolon colon", raw: "10.1234/abc,;:", want: "10.1234/abc", wantOK: true},
		{name: "paired paren kept", raw: "10.1234/abc(def)", want: "10.1234/abc(def)", wantOK: true},
		{name: "unpaired trailing paren removed", raw: "10.1234/abc)", want: "10.1234/abc", wantOK: true},
		{name: "unpaired trailing bracket removed", raw: "10.1234/abc]", want: "10.1234/abc", wantOK: true},
		{name: "unpaired trailing brace removed", raw: "10.1234/abc}", want: "10.1234/abc", wantOK: true},
		{name: "paired then trailing junk", raw: "10.1234/abc(def).", want: "10.1234/abc(def)", wantOK: true},
		{name: "internal period kept", raw: "10.1234/abc.def", want: "10.1234/abc.def", wantOK: true},
		{name: "empty", raw: "", wantOK: false},
		{name: "whitespace only", raw: "   ", wantOK: false},
		{name: "embedded space", raw: "10.1234/foo bar", wantOK: false},
		{name: "control char", raw: "10.1234/foo\x01bar", wantOK: false},
		{name: "bad prefix", raw: "11.1234/abc", wantOK: false},
		{name: "registrant too short", raw: "10.123/abc", wantOK: false},
		{name: "registrant too long", raw: "10.1234567890/abc", wantOK: false},
		{name: "missing suffix", raw: "10.1234/", wantOK: false},
		{name: "missing slash", raw: "10.1234", wantOK: false},
		{name: "non digit registrant", raw: "10.12a4/abc", wantOK: false},
		{name: "url encoded doi path", raw: "https://doi.org/10.1234%2Ffoo%2Bbar", want: "10.1234/foo+bar", wantOK: true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := NormalizeDOI(tt.raw)
			if ok != tt.wantOK {
				t.Fatalf("ok=%v want %v (got %q)", ok, tt.wantOK, got)
			}
			if ok && got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}
