package apperr

import (
	"errors"
	"fmt"
	"testing"
)

func TestCodeOfWrappedError(t *testing.T) {
	err := fmt.Errorf("outer: %w", Wrap(CodeRateLimited, "provider throttled", errors.New("429")))
	if got := CodeOf(err); got != CodeRateLimited {
		t.Fatalf("CodeOf() = %q, want %q", got, CodeRateLimited)
	}
}

func TestCodeOfUnknownError(t *testing.T) {
	if got := CodeOf(errors.New("unknown")); got != CodeInternal {
		t.Fatalf("CodeOf() = %q, want %q", got, CodeInternal)
	}
}
