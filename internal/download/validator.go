package download

import (
	"academic-search/internal/apperr"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// strictPDFValidator validates PDF structure with pdfcpu in strict mode.
type strictPDFValidator struct{}

// NewStrictPDFValidator returns a Validator that uses pdfcpu ValidationStrict.
func NewStrictPDFValidator() Validator {
	return strictPDFValidator{}
}

// Validate runs strict pdfcpu validation on path.
func (strictPDFValidator) Validate(path string) error {
	if path == "" {
		return apperr.New(apperr.CodeInvalidArgument, "pdf path is required")
	}
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationStrict
	if err := api.ValidateFile(path, conf); err != nil {
		return apperr.Wrap(apperr.CodeCorrupted, "strict pdf validation failed", err)
	}
	return nil
}
