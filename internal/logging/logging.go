// Package logging configures structured process logging.
package logging

import (
	"io"
	"log/slog"
	"os"
)

// New creates a JSON logger. Pass nil to write to stderr.
func New(output io.Writer, level slog.Level) *slog.Logger {
	if output == nil {
		output = os.Stderr
	}
	return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level}))
}
