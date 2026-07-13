package domain

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// NormalizeDOI normalizes a raw DOI string into the canonical lowercase form
// without resolver prefixes. It returns false when the value is not a valid DOI.
func NormalizeDOI(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	// Reject embedded whitespace/control characters in the remaining string.
	if containsForbiddenWhitespace(s) {
		return "", false
	}

	s = stripDOIPrefix(s)
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}

	decoded, err := url.PathUnescape(s)
	if err != nil {
		// Keep the original path segment when percent-decoding fails so that
		// otherwise valid DOIs with literal percent signs can still be checked.
		decoded = s
	}
	s = strings.TrimSpace(decoded)
	if s == "" {
		return "", false
	}

	s = strings.ToLower(s)
	s = trimTrailingDOIJunk(s)
	if s == "" || containsForbiddenWhitespace(s) {
		return "", false
	}
	if !isValidDOIShape(s) {
		return "", false
	}
	return s, true
}

func stripDOIPrefix(s string) string {
	lower := strings.ToLower(s)
	prefixes := []string{
		"https://doi.org/",
		"http://doi.org/",
		"https://dx.doi.org/",
		"http://dx.doi.org/",
		"doi:",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return s[len(p):]
		}
	}
	return s
}

func containsForbiddenWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// trimTrailingDOIJunk removes trailing punctuation and only unpaired closing
// brackets. Paired brackets that belong to the DOI body are preserved.
func trimTrailingDOIJunk(s string) string {
	for s != "" {
		r, size := utf8.DecodeLastRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			break
		}
		switch r {
		case '.', ',', ';', ':':
			s = s[:len(s)-size]
			continue
		case ')', ']', '}':
			if hasUnmatchedCloser(s, r) {
				s = s[:len(s)-size]
				continue
			}
			return s
		default:
			return s
		}
	}
	return s
}

// hasUnmatchedCloser reports whether the final closer rune is unmatched within s.
func hasUnmatchedCloser(s string, closer rune) bool {
	opener := matchingOpener(closer)
	if opener == 0 {
		return false
	}
	depth := 0
	for _, r := range s {
		switch r {
		case opener:
			depth++
		case closer:
			depth--
		}
	}
	// depth < 0 means more closers than openers overall; the trailing closer is unpaired.
	return depth < 0
}

func matchingOpener(closer rune) rune {
	switch closer {
	case ')':
		return '('
	case ']':
		return '['
	case '}':
		return '{'
	default:
		return 0
	}
}

// isValidDOIShape checks 10.<registrant>/<suffix> with a 4-9 digit registrant.
func isValidDOIShape(s string) bool {
	if !strings.HasPrefix(s, "10.") {
		return false
	}
	rest := s[3:]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return false
	}
	registrant := rest[:slash]
	suffix := rest[slash+1:]
	if len(registrant) < 4 || len(registrant) > 9 {
		return false
	}
	for _, r := range registrant {
		if r < '0' || r > '9' {
			return false
		}
	}
	if suffix == "" {
		return false
	}
	return true
}
