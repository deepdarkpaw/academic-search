package htmlx

import (
	"strings"
	"testing"
)

func TestMetadataAndChallenge(t *testing.T) {
	data := []byte(`<html><head>
<meta name="citation_author" content="A">
<meta name="citation_author" content="B">
<meta property="dc.title" content="Title">
</head></html>`)
	metadata, err := ParseMetadata(data)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.First("dc.title") != "Title" || len(metadata.All("citation_author")) != 2 {
		t.Fatalf("metadata = %#v", metadata)
	}
	if !IsChallengePage([]byte("<title>Access Verification</title>")) {
		t.Fatal("challenge page was not detected")
	}
	if IsChallengePage(data) {
		t.Fatal("normal metadata page marked as challenge")
	}
}

func TestReadBoundedAndResolveURL(t *testing.T) {
	if _, err := ReadBounded(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("oversized HTML was accepted")
	}
	got, err := ResolveURL("https://example.com/base/", "../paper.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://example.com/paper.pdf" {
		t.Fatalf("resolved URL = %q", got)
	}
}
