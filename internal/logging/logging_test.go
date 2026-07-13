package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestNewWritesJSON(t *testing.T) {
	var output bytes.Buffer
	New(&output, slog.LevelInfo).Info("ready", "provider", "crossref")

	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatalf("log is not JSON: %v", err)
	}
	if entry["msg"] != "ready" || entry["provider"] != "crossref" {
		t.Fatalf("unexpected log entry: %#v", entry)
	}
}
