package venue

import (
	"strings"
	"unicode"
)

// NormalizeISSN validates an 8-character ISSN check digit and returns the
// canonical form NNNN-NNNX. Hyphens and surrounding whitespace are accepted.
func NormalizeISSN(value string) (string, bool) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return "", false
	}

	digits := make([]byte, 0, 8)
	for _, r := range raw {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		switch {
		case r >= '0' && r <= '9':
			digits = append(digits, byte(r))
		case r == 'X' || r == 'x':
			digits = append(digits, 'X')
		default:
			return "", false
		}
	}
	if len(digits) != 8 {
		return "", false
	}
	for i := 0; i < 7; i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return "", false
		}
	}
	if digits[7] != 'X' && (digits[7] < '0' || digits[7] > '9') {
		return "", false
	}
	if !issnCheckDigitValid(digits) {
		return "", false
	}
	return string(digits[:4]) + "-" + string(digits[4:]), true
}

func issnCheckDigitValid(digits []byte) bool {
	sum := 0
	for i := 0; i < 7; i++ {
		sum += int(digits[i]-'0') * (8 - i)
	}
	remainder := sum % 11
	expected := (11 - remainder) % 11
	if expected == 10 {
		return digits[7] == 'X'
	}
	return digits[7] == byte('0'+expected)
}
