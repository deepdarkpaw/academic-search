package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"academic-search/internal/config"
	"academic-search/internal/mcpserver"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

func isolateLauncherEnvironment(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"DATA_DIR", "DOWNLOAD_DIR", "DATABASE_PATH", "VENUES_FILE"} {
		t.Setenv("ACADEMIC_SEARCH_"+name, "")
	}
	for name := range config.Default().Providers {
		for _, suffix := range []string{"API_KEY", "EMAIL", "TOKEN", "COOKIE", "COOKIE_HOST", "INSTITUTION_TOKEN", "ENABLED"} {
			t.Setenv(strings.ToUpper(name)+"_"+suffix, "")
		}
	}
	root := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("AppData", root)
	case "darwin":
		t.Setenv("HOME", root)
	case "plan9":
		t.Setenv("home", root)
	default:
		t.Setenv("XDG_CONFIG_HOME", root)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "academic-search")
}

func TestStdioProcessInitializeListAndCall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process build in short mode")
	}
	binaryName := "academic-search"
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binaryPath := filepath.Join(t.TempDir(), binaryName)
	build := exec.Command("go", "build", "-o", binaryPath, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build process binary: %v\n%s", err, output)
	}
	for _, mode := range []string{"exe-only", "client-env", "optional-yaml-and-env"} {
		t.Run(mode, func(t *testing.T) {
			dataRoot := isolateLauncherEnvironment(t)
			workDir := t.TempDir()
			args := []string{}
			serverName := "academic-search"
			if mode != "exe-only" {
				dataRoot = filepath.Join(t.TempDir(), "state")
				t.Setenv("ACADEMIC_SEARCH_DATA_DIR", dataRoot)
				t.Setenv("ACADEMIC_SEARCH_DOWNLOAD_DIR", filepath.Join(dataRoot, "papers"))
				for _, name := range []string{"OPENALEX", "IEEE", "WOS", "SPRINGER", "SCIENCEDIRECT"} {
					t.Setenv(name+"_API_KEY", "process-only-"+name+"-secret")
				}
				t.Setenv("UNPAYWALL_EMAIL", "reader@research.invalid")
			}
			if mode == "optional-yaml-and-env" {
				serverName = "academic-search-configured"
				configPath := filepath.Join(t.TempDir(), "config.yaml")
				content := "server:\n  name: " + serverName + "\nproviders:\n  ieee:\n    enabled: false\n    credential_ref: deliberately-missing-keyring-ref\n"
				if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				args = []string{"--config", configPath}
			}
			// The binary and optional configuration are elsewhere; this directory is empty.
			t.Chdir(workDir)
			mcpClient, err := client.NewStdioMCPClient(binaryPath, os.Environ(), args...)
			if err != nil {
				t.Fatalf("start stdio client: %v", err)
			}
			defer mcpClient.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			initialize := mcp.InitializeRequest{}
			initialize.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
			initialize.Params.ClientInfo = mcp.Implementation{Name: "process-test", Version: "1.0.0"}
			initialized, err := mcpClient.Initialize(ctx, initialize)
			if err != nil {
				_ = mcpClient.Close()
				var stderr []byte
				if reader, ok := client.GetStderr(mcpClient); ok {
					stderr, _ = io.ReadAll(reader)
				}
				t.Fatalf("initialize over stdio: %v\nstderr: %s", err, stderr)
			}
			if initialized.ServerInfo.Name != serverName {
				t.Fatalf("server name=%q want=%q", initialized.ServerInfo.Name, serverName)
			}
			tools, err := mcpClient.ListTools(ctx, mcp.ListToolsRequest{})
			if err != nil || len(tools.Tools) != 10 {
				t.Fatalf("list tools: %v", err)
			}
			call := func(name string) []byte {
				t.Helper()
				request := mcp.CallToolRequest{}
				request.Params.Name = name
				request.Params.Arguments = map[string]any{}
				result, err := mcpClient.CallTool(ctx, request)
				if err != nil || result == nil || result.IsError {
					t.Fatalf("call %s: %v", name, err)
				}
				raw, err := json.Marshal(result.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), "process-only-") {
					t.Fatal("environment credential appeared in MCP output")
				}
				return raw
			}
			var venues mcpserver.ToolResult[mcpserver.ListVenuesOutput]
			if err := json.Unmarshal(call("list_venues"), &venues); err != nil {
				t.Fatal(err)
			}
			if venues.Data == nil || len(venues.Data.Venues) != 185 {
				t.Fatal("embedded 185-journal catalog not available")
			}
			var status mcpserver.ToolResult[mcpserver.ServiceStatusOutput]
			if err := json.Unmarshal(call("service_status"), &status); err != nil || status.Data == nil {
				t.Fatalf("decode status: %v", err)
			}
			if mode != "exe-only" {
				for _, p := range status.Data.Providers {
					switch string(p.Provider) {
					case "openalex", "ieee", "wos", "springer", "sciencedirect", "unpaywall":
						if !p.Enabled || len(p.MissingCredentials) != 0 {
							t.Fatalf("provider %s not enabled from launcher environment", p.Provider)
						}
					}
				}
			}
			_ = mcpClient.Close()
			if _, err := os.Stat(filepath.Join(dataRoot, "academic-search.db")); err != nil {
				t.Fatalf("database not created in application data directory: %v", err)
			}
			entries, err := os.ReadDir(workDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("process unexpectedly wrote files in launch directory: %v", err)
			}
		})
	}
}
