package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"academic-search/internal/bootstrap"
	"academic-search/internal/config"
	"academic-search/internal/logging"

	"github.com/mark3labs/mcp-go/server"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		// Generic error only; never write secrets or MCP payloads to logs.
		logging.New(nil, slog.LevelInfo).Error("service stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("academic-search", flag.ContinueOnError)
	// Keep flag parse errors off stdout so MCP stdio remains clean.
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "", "optional YAML configuration; environment variables take precedence")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	logger := logging.New(nil, slog.LevelInfo)
	runtime, err := bootstrap.Build(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()

	if err := server.ServeStdio(runtime.Server); err != nil {
		return fmt.Errorf("serve stdio: %w", err)
	}
	return nil
}
