package download

import (
	"os"
	"path/filepath"
	"testing"

	"academic-search/internal/apperr"
)

func TestStrictPDFValidatorAcceptsFixture(t *testing.T) {
	v := NewStrictPDFValidator()
	path := filepath.Join("testdata", "valid.pdf")
	if err := v.Validate(path); err != nil {
		t.Fatalf("expected valid fixture to pass strict validation: %v", err)
	}
}

func TestStrictPDFValidatorRejectsCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.pdf")
	content := []byte("%PDF-1.4\n1 0 obj<<>>endobj\nstartxref\n0\n%%EOF\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	v := NewStrictPDFValidator()
	err := v.Validate(path)
	if err == nil {
		t.Fatal("expected strict validation failure")
	}
	if apperr.CodeOf(err) != apperr.CodeCorrupted {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}
