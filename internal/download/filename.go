package download

import (
	"path/filepath"
	"strings"
	"unicode"

	"academic-search/internal/apperr"
)

// reservedWindowsNames are case-insensitive device names rejected on Windows.
var reservedWindowsNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SafeFilename sanitizes a user-provided filename to a single basename ending in .pdf.
// It rejects path traversal, absolute paths, control characters, and reserved Windows names.
func SafeFilename(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename is required")
	}
	// Reject separators and traversal before basenaming.
	if strings.ContainsAny(name, `/\`) {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename must not contain path separators")
	}
	if filepath.IsAbs(name) {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename must not be absolute")
	}
	base := filepath.Base(name)
	if base == "." || base == ".." || base != name {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename must be a plain basename")
	}
	for _, r := range base {
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			return "", apperr.New(apperr.CodeInvalidArgument, "filename contains control or non-printable characters")
		}
	}
	// Reject Windows reserved device names (with or without extension).
	stem := base
	if i := strings.LastIndex(base, "."); i > 0 {
		stem = base[:i]
	}
	if _, reserved := reservedWindowsNames[strings.ToUpper(stem)]; reserved {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename uses a reserved Windows name")
	}
	if _, reserved := reservedWindowsNames[strings.ToUpper(base)]; reserved {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename uses a reserved Windows name")
	}

	lower := strings.ToLower(base)
	if !strings.HasSuffix(lower, ".pdf") {
		base = base + ".pdf"
	} else if !strings.HasSuffix(base, ".pdf") {
		// Normalize extension case to .pdf while preserving stem.
		base = base[:len(base)-4] + ".pdf"
	}
	if base == ".pdf" || strings.TrimSpace(base) == ".pdf" {
		return "", apperr.New(apperr.CodeInvalidArgument, "filename stem is required")
	}
	return base, nil
}
