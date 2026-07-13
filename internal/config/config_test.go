package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadOverlaysDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("server:\n  name: test-service\ncache:\n  ttl: 2h\n  max_bytes: 1024\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Name != "test-service" || cfg.Cache.TTL != 2*time.Hour {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Paths.DownloadRoot != "downloads" {
		t.Fatalf("defaults were not preserved: %+v", cfg.Paths)
	}
}

func TestValidateRejectsUnboundedDownload(t *testing.T) {
	cfg := Default()
	cfg.Download.MaxBytes = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() accepted zero max_bytes")
	}
}
