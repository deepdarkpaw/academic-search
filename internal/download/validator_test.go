package download

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"academic-search/internal/apperr"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// fixturePDF is a readable single-page PDF with the same omitted font field
// seen in the real arXiv samples. Build the xref mechanically for portability.
func fixturePDF() []byte {
	const content = "BT /F1 12 Tf 10 30 Td (A) Tj ET\n"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /MediaBox [0 0 100 100] /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 65 /LastChar 65 /Widths [667] /FontDescriptor 6 0 R >>",
		"<< /Type /FontDescriptor /FontName /Helvetica /Flags 32 /FontBBox [0 -100 1000 1000] /ItalicAngle 0 /Ascent 720 /Descent -200 /CapHeight 700 /StemV 80 >>",
	}
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.7\n")
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return pdf.Bytes()
}

func TestPDFValidatorAcceptsMissingFontFamily(t *testing.T) {
	v := NewPDFValidator()
	path := filepath.Join(t.TempDir(), "readable.pdf")
	if err := os.WriteFile(path, fixturePDF(), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationStrict
	if err := api.ValidateFile(path, conf); err == nil || !strings.Contains(err.Error(), "FontFamily") {
		t.Fatalf("fixture must reproduce the strict conformance failure: %v", err)
	}
	if err := v.Validate(path); err != nil {
		t.Fatalf("expected readable PDF to pass structural validation: %v", err)
	}
}

func TestPDFValidatorRejectsCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pdf")
	content := []byte("%PDF-1.4\n1 0 obj<<>>endobj\nstartxref\n0\n%%EOF\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewPDFValidator().Validate(path); apperr.CodeOf(err) != apperr.CodeCorrupted {
		t.Fatalf("code=%s err=%v", apperr.CodeOf(err), err)
	}
}
