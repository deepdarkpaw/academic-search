// Command academic-search-credential manages OS keyring secrets referenced by config.
//
// Usage:
//
//	academic-search-credential [--config PATH] set REF
//	academic-search-credential [--config PATH] delete REF
//	academic-search-credential [--config PATH] status REF
//
// Secrets are never written to stdout, stderr, or error messages.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"academic-search/internal/config"
	"academic-search/internal/secret"

	"golang.org/x/term"
)

// maxSecretBytes matches internal/secret (1 MiB).
const maxSecretBytes = 1 << 20

// usageText is printed to stderr on malformed invocation.
const usageText = `usage: academic-search-credential [--config PATH] set REF | delete REF | status REF`

// Options configures a single CLI invocation. Tests inject Store and I/O.
type Options struct {
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// NewStore builds the credential store. When nil, OS keyring is used.
	NewStore func(service string) (secret.Store, error)
	// IsTerminal reports whether fd is a terminal. When nil, term.IsTerminal is used.
	IsTerminal func(fd int) bool
	// ReadPassword reads a hidden line from the terminal. When nil, term.ReadPassword is used.
	ReadPassword func(fd int) ([]byte, error)
}

func main() {
	err := run(context.Background(), Options{
		Args:   os.Args[1:],
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	if err != nil {
		// Avoid printing the error twice when run already wrote a usage line.
		if !errors.Is(err, errUsage) {
			fmt.Fprintln(os.Stderr, "error:", sanitizeCLIError(err))
		}
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

func run(ctx context.Context, opts Options) error {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.NewStore == nil {
		opts.NewStore = func(service string) (secret.Store, error) {
			return secret.NewKeyring(service)
		}
	}
	if opts.IsTerminal == nil {
		opts.IsTerminal = term.IsTerminal
	}
	if opts.ReadPassword == nil {
		opts.ReadPassword = term.ReadPassword
	}

	flags := flag.NewFlagSet("academic-search-credential", flag.ContinueOnError)
	// Keep parse diagnostics off stdout (MCP clients may share config paths).
	flags.SetOutput(opts.Stderr)
	configPath := flags.String("config", "", "optional YAML configuration; environment variables take precedence")
	if err := flags.Parse(opts.Args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	args := flags.Args()
	if len(args) != 2 {
		fmt.Fprintln(opts.Stderr, usageText)
		return errUsage
	}
	command := strings.TrimSpace(args[0])
	ref := strings.TrimSpace(args[1])
	if command == "" || ref == "" {
		fmt.Fprintln(opts.Stderr, usageText)
		return errUsage
	}
	if command != "set" && command != "delete" && command != "status" {
		fmt.Fprintln(opts.Stderr, usageText)
		return errUsage
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	store, err := opts.NewStore(cfg.Server.Name)
	if err != nil {
		return errors.New("open credential store failed")
	}

	switch command {
	case "set":
		return cmdSet(ctx, store, ref, opts)
	case "delete":
		return cmdDelete(ctx, store, ref, opts)
	case "status":
		return cmdStatus(ctx, store, ref, opts)
	}
	return errUsage
}

func cmdSet(ctx context.Context, store secret.Store, ref string, opts Options) error {
	value, err := readSecret(opts)
	if err != nil {
		return err
	}
	if err := store.Set(ctx, ref, value); err != nil {
		return errors.New("set credential failed")
	}
	fmt.Fprintf(opts.Stderr, "credential set: %s\n", ref)
	return nil
}

func cmdDelete(ctx context.Context, store secret.Store, ref string, opts Options) error {
	if err := store.Delete(ctx, ref); err != nil {
		return errors.New("delete credential failed")
	}
	fmt.Fprintf(opts.Stderr, "credential deleted: %s\n", ref)
	return nil
}

func cmdStatus(ctx context.Context, store secret.Store, ref string, opts Options) error {
	_, found, err := store.Get(ctx, ref)
	if err != nil {
		return errors.New("check credential status failed")
	}
	if found {
		fmt.Fprintln(opts.Stdout, "exists")
	} else {
		fmt.Fprintln(opts.Stdout, "missing")
	}
	return nil
}

// readSecret loads a secret from a hidden terminal prompt or bounded stdin.
// Only trailing CR/LF are stripped; empty and oversized values are rejected.
func readSecret(opts Options) (string, error) {
	var raw []byte
	var err error

	if isReaderTerminal(opts.Stdin, opts.IsTerminal) {
		fd := fileFD(opts.Stdin)
		fmt.Fprint(opts.Stderr, "Enter secret (input hidden): ")
		raw, err = opts.ReadPassword(fd)
		fmt.Fprintln(opts.Stderr) // finish the prompt line after hidden input
		if err != nil {
			return "", errors.New("read secret from terminal failed")
		}
	} else {
		// Permit at most one trailing CRLF beyond the value limit.
		limited := io.LimitReader(opts.Stdin, int64(maxSecretBytes)+3)
		raw, err = io.ReadAll(limited)
		if err != nil {
			return "", errors.New("read secret from stdin failed")
		}
		if len(raw) > maxSecretBytes+2 {
			return "", errors.New("secret value exceeds 1MB limit")
		}
	}

	// Remove one trailing newline sequence (password managers commonly append one).
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	raw = bytes.TrimSuffix(raw, []byte("\r"))
	if len(raw) == 0 {
		return "", errors.New("secret value is empty")
	}
	if len(raw) > maxSecretBytes {
		return "", errors.New("secret value exceeds 1MB limit")
	}
	return string(raw), nil
}

func isReaderTerminal(r io.Reader, check func(fd int) bool) bool {
	f, ok := r.(*os.File)
	if !ok || check == nil {
		return false
	}
	return check(int(f.Fd()))
}

func fileFD(r io.Reader) int {
	if f, ok := r.(*os.File); ok {
		return int(f.Fd())
	}
	return 0
}

// sanitizeCLIError reduces free-form errors to short, non-secret text for display.
func sanitizeCLIError(err error) string {
	if err == nil {
		return ""
	}
	// Known local messages are already safe.
	msg := err.Error()
	if msg == "" {
		return "operation failed"
	}
	// Cap length to avoid accidentally large dumps.
	if len(msg) > 512 {
		return "operation failed"
	}
	return msg
}
