package bootstrap_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"academic-search/internal/bootstrap"
	"academic-search/internal/config"
	"academic-search/internal/domain"
	"academic-search/internal/logging"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

func testConfig(t *testing.T) (config.Config, *slog.Logger) {
	t.Helper()
	root := t.TempDir()
	venuesSrc := filepath.Join("..", "..", "configs", "venues.yaml")
	venuesDst := filepath.Join(root, "venues.yaml")
	data, err := os.ReadFile(venuesSrc)
	if err != nil {
		t.Fatalf("read venues fixture: %v", err)
	}
	if err := os.WriteFile(venuesDst, data, 0o600); err != nil {
		t.Fatalf("copy venues: %v", err)
	}

	cfg := config.Default()
	cfg.Server.Name = "academic-search-test"
	cfg.Server.Version = "test"
	cfg.Paths.DataRoot = filepath.Join(root, "data")
	cfg.Paths.DownloadRoot = filepath.Join(root, "downloads")
	cfg.Paths.Venues = venuesDst
	cfg.Database.Path = filepath.Join(root, "data", "test.db")
	cfg.Cache.TTL = time.Hour
	cfg.Cache.MaxBytes = 1 << 20
	cfg.Download.Concurrency = 2
	cfg.Download.MaxBytes = 1 << 20

	// Force constructors-only network providers; no live calls in this package.
	// Unpaywall placeholder email => missing credentials / disabled.
	// IEEE enabled with credential_ref but no keyring material => missing credentials.
	u := cfg.Providers["unpaywall"]
	u.Enabled = true
	u.Email = "researcher@example.com"
	cfg.Providers["unpaywall"] = u

	ieee := cfg.Providers["ieee"]
	ieee.Enabled = true
	ieee.CredentialRef = "ieee_api_key_missing"
	ieee.RefreshTokenRef = ""
	ieee.CookieRef = ""
	cfg.Providers["ieee"] = ieee

	// Keep experimental providers disabled (constructors not required).
	for _, name := range []string{"optica", "opticsjournal", "sciengine"} {
		p := cfg.Providers[name]
		p.Enabled = false
		cfg.Providers[name] = p
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("config validate: %v", err)
	}

	// Logger must not touch stdout.
	logger := logging.New(io.Discard, slog.LevelInfo)
	return cfg, logger
}

func TestBuildRuntimeListToolsAndClose(t *testing.T) {
	// Capture accidental stdout writes.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	t.Cleanup(func() {
		os.Stdout = oldStdout
		_ = w.Close()
		_ = r.Close()
	})

	cfg, logger := testConfig(t)
	ctx := context.Background()

	rt, err := bootstrap.Build(ctx, cfg, logger)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if rt == nil || rt.Server == nil {
		t.Fatal("expected non-nil runtime and server")
	}

	// In-process MCP: ListTools, list_venues, service_status.
	c, err := client.NewInProcessClient(rt.Server)
	if err != nil {
		t.Fatalf("NewInProcessClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "bootstrap-test", Version: "1.0.0"}
	if _, err := c.Initialize(ctx, initReq); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	listed, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if listed == nil || len(listed.Tools) != 10 {
		t.Fatalf("expected 10 tools, got %d", len(listed.Tools))
	}

	// list_venues
	lvReq := mcp.CallToolRequest{}
	lvReq.Params.Name = "list_venues"
	lvReq.Params.Arguments = map[string]any{}
	lvRes, err := c.CallTool(ctx, lvReq)
	if err != nil {
		t.Fatalf("list_venues: %v", err)
	}
	if lvRes == nil || lvRes.IsError {
		t.Fatalf("list_venues error: %+v", lvRes)
	}

	// service_status
	stReq := mcp.CallToolRequest{}
	stReq.Params.Name = "service_status"
	stReq.Params.Arguments = map[string]any{}
	stRes, err := c.CallTool(ctx, stReq)
	if err != nil {
		t.Fatalf("service_status: %v", err)
	}
	if stRes == nil || stRes.IsError {
		t.Fatalf("service_status error: %+v", stRes)
	}

	// Status expectations via second Build path already covered; re-check through structured content text.
	raw := mustMarshal(t, stRes.StructuredContent)
	if !strings.Contains(raw, string(domain.ProviderUnpaywall)) {
		t.Fatalf("status missing unpaywall: %s", raw)
	}
	if !strings.Contains(raw, string(domain.ProviderIEEE)) {
		t.Fatalf("status missing ieee: %s", raw)
	}
	if !strings.Contains(raw, "email") && !strings.Contains(raw, "missing") {
		t.Fatalf("expected unpaywall missing email status, got %s", raw)
	}
	if !strings.Contains(raw, "api_key") && !strings.Contains(raw, "missing") {
		t.Fatalf("expected ieee missing credentials status, got %s", raw)
	}
	if !strings.Contains(raw, "opticsjournal") {
		t.Fatalf("expected opticsjournal status, got %s", raw)
	}

	// Close twice (idempotent).
	if err := rt.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("Close #2: %v", err)
	}

	// Ensure no stdout pollution during Build/tools/Close.
	_ = w.Close()
	os.Stdout = oldStdout
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("stdout was written (%d bytes): %q", buf.Len(), buf.String())
	}
}

func TestBuildNilLoggerAndMissingVenues(t *testing.T) {
	cfg, _ := testConfig(t)
	rt, err := bootstrap.Build(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Build with nil logger: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	cfg.Paths.Venues = filepath.Join(t.TempDir(), "missing-venues.yaml")
	if _, err := bootstrap.Build(context.Background(), cfg, logging.New(io.Discard, slog.LevelInfo)); err == nil {
		t.Fatal("expected missing venues error")
	}
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
