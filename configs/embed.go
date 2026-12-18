// Package configs contains the built-in journal catalog distributed with the executable.
package configs

import (
	_ "embed"
	"io"
	"strings"
)

//go:embed venues.yaml
var venuesYAML string

// Venues returns a reader over the built-in journal catalog.
func Venues() io.Reader {
	return strings.NewReader(venuesYAML)
}
