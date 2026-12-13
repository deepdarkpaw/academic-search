package download

import (
	"sync"

	"academic-search/internal/apperr"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

type pdfValidator struct{}

var configurePDFCPU sync.Once

// NewPDFValidator checks the structure as a PDF reader would, not as a PDF
// authoring conformance checker. The transfer also checks magic and EOF.
func NewPDFValidator() Validator {
	configurePDFCPU.Do(api.DisableConfigDir)
	return pdfValidator{}
}

func (pdfValidator) Validate(path string) error {
	if path == "" {
		return apperr.New(apperr.CodeInvalidArgument, "pdf path is required")
	}
	conf := model.NewDefaultConfiguration()
	// Published files can omit nonessential fields such as FontFamily.
	// Always validate in reader-compatible mode, never accept an unparsed PDF.
	conf.ValidationMode = model.ValidationRelaxed
	conf.Offline = true
	conf.ValidateLinks = false
	conf.Optimize = false
	if err := api.ValidateFile(path, conf); err != nil {
		return apperr.Wrap(apperr.CodeCorrupted, "PDF structure validation failed", err)
	}
	return nil
}
