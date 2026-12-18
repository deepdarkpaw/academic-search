package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"academic-search/internal/config"
)

func TestRunParsesConfigFlag(t *testing.T) {
	// Compile-time / package-level smoke: ensure run rejects missing config file.
	err := run(context.Background(), []string{"--config", filepath.Join(t.TempDir(), "nope.yaml")})
	if err == nil {
		t.Fatal("expected missing config error")
	}
}

func TestRunRequiresValidConfigWhenProvided(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	// Invalid: download max_bytes zero after load overlay is hard; write partial that fails validation.
	// Use empty server name via overlay that clears required field.
	content := []byte("server:\n  name: \"\"\n")
	if err := os.WriteFile(cfgPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), []string{"--config", cfgPath})
	if err == nil {
		t.Fatal("expected validation error")
	}
}

func TestDefaultConfigLoadPathEmpty(t *testing.T) {
	// Empty path uses defaults; run would then try ServeStdio and block.
	// Validate config.Load defaults instead at package boundary.
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Name == "" || cfg.Cache.TTL <= 0 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	// Touch time package so gofmt stays clean if used by future assertions.
	_ = time.Second
}
