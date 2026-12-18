package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"academic-search/internal/secret"
)

func testOpts(store secret.Store, args []string, stdin io.Reader) (Options, *bytes.Buffer, *bytes.Buffer) {
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	return Options{
		Args:   args,
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		NewStore: func(service string) (secret.Store, error) {
			if service == "" {
				return nil, errors.New("empty service")
			}
			return store, nil
		},
		IsTerminal: func(fd int) bool { return false },
	}, stdout, stderr
}

func TestSetStatusDelete(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	secretValue := "test-api-key-value-xyz"

	opts, _, stderr := testOpts(store, []string{"set", "openalex_api_key"}, strings.NewReader(secretValue+"\n"))
	if err := run(ctx, opts); err != nil {
		t.Fatalf("set: %v", err)
	}
	if !strings.Contains(stderr.String(), "openalex_api_key") {
		t.Fatalf("expected ref in progress output, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), secretValue) {
		t.Fatal("secret leaked into stderr on set")
	}

	opts, stdout, stderr := testOpts(store, []string{"status", "openalex_api_key"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatalf("status exists: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "exists" {
		t.Fatalf("status = %q, want exists", got)
	}
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatal("secret leaked on status")
	}

	opts, _, stderr = testOpts(store, []string{"delete", "openalex_api_key"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !strings.Contains(stderr.String(), "deleted") {
		t.Fatalf("expected deleted progress, got %q", stderr.String())
	}

	opts, stdout, _ = testOpts(store, []string{"status", "openalex_api_key"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatalf("status missing: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "missing" {
		t.Fatalf("status = %q, want missing", got)
	}

	opts, _, _ = testOpts(store, []string{"delete", "openalex_api_key"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
}

func TestSetEmptyRejected(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()

	for name, input := range map[string]string{
		"empty":   "",
		"newline": "\n",
		"crlf":    "\r\n",
		"only_cr": "\r",
	} {
		t.Run(name, func(t *testing.T) {
			opts, stdout, stderr := testOpts(store, []string{"set", "empty_ref"}, strings.NewReader(input))
			err := run(ctx, opts)
			if err == nil {
				t.Fatal("expected empty secret error")
			}
			combined := err.Error() + stdout.String() + stderr.String()
			if !strings.Contains(strings.ToLower(combined), "empty") {
				t.Fatalf("expected empty-related error, got %v", err)
			}
			opts, stdout, _ = testOpts(store, []string{"status", "empty_ref"}, nil)
			if err := run(ctx, opts); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(stdout.String()); got != "missing" {
				t.Fatalf("status = %q, want missing after empty set", got)
			}
		})
	}
}

func TestSetOversizedRejected(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	oversized := strings.Repeat("A", maxSecretBytes+1)
	opts, stdout, stderr := testOpts(store, []string{"set", "big_ref"}, strings.NewReader(oversized))
	err := run(ctx, opts)
	if err == nil {
		t.Fatal("expected oversized error")
	}
	combined := err.Error() + stdout.String() + stderr.String()
	if strings.Contains(combined, oversized) {
		t.Fatal("oversized secret leaked into outputs or error")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "1mb") &&
		!strings.Contains(strings.ToLower(err.Error()), "limit") {
		t.Fatalf("expected size limit error, got %v", err)
	}

	opts, stdout, _ = testOpts(store, []string{"status", "big_ref"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "missing" {
		t.Fatalf("status = %q, want missing after oversized set", got)
	}
}

func TestSetDoesNotAcceptTruncatedOversizedInput(t *testing.T) {
	store := secret.NewMemory()
	input := strings.Repeat("A", maxSecretBytes) + "\nextra"
	opts, _, _ := testOpts(store, []string{"set", "truncated_ref"}, strings.NewReader(input))
	if err := run(context.Background(), opts); err == nil {
		t.Fatal("expected oversized input to be rejected")
	}
	if _, found, err := store.Get(context.Background(), "truncated_ref"); err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
}

func TestSetMaxSizeAccepted(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	exact := strings.Repeat("B", maxSecretBytes)
	opts, _, _ := testOpts(store, []string{"set", "max_ref"}, strings.NewReader(exact))
	if err := run(ctx, opts); err != nil {
		t.Fatalf("exact max size should be accepted: %v", err)
	}
	opts, stdout, _ := testOpts(store, []string{"status", "max_ref"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "exists" {
		t.Fatalf("status = %q, want exists", got)
	}
}

func TestSetStripsOnlyTrailingCRLF(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	raw := "  key-with-space  "
	opts, _, _ := testOpts(store, []string{"set", "space_ref"}, strings.NewReader(raw+"\r\n"))
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.Get(ctx, "space_ref")
	if err != nil || !found {
		t.Fatalf("get: found=%v err=%v", found, err)
	}
	if got != raw {
		t.Fatalf("stored %q, want %q", got, raw)
	}
}

func TestMalformedArgs(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()

	cases := []struct {
		name string
		args []string
	}{
		{"none", nil},
		{"only_cmd", []string{"set"}},
		{"extra", []string{"set", "a", "b"}},
		{"unknown", []string{"list", "a"}},
		{"empty_cmd", []string{"", "a"}},
		{"empty_ref", []string{"status", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, _, _ := testOpts(store, tc.args, nil)
			err := run(ctx, opts)
			if err == nil {
				t.Fatal("expected usage error")
			}
		})
	}
}

func TestNoSecretLeakage(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	secretValue := "pipe-secret-should-not-leak-XYZ"

	opts, stdout, stderr := testOpts(store, []string{"set", "pipe_ref"}, strings.NewReader(secretValue+"\n"))
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatalf("secret leaked on set: %q", stdout.String()+stderr.String())
	}

	opts, stdout, stderr = testOpts(store, []string{"status", "pipe_ref"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatal("secret leaked on status")
	}

	opts, stdout, stderr = testOpts(store, []string{"delete", "pipe_ref"}, nil)
	if err := run(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatal("secret leaked on delete")
	}
}

type leakingStore struct{ secret string }

func (s leakingStore) Get(context.Context, string) (string, bool, error) {
	return "", false, errors.New("backend echoed " + s.secret)
}
func (s leakingStore) Set(context.Context, string, string) error {
	return errors.New("backend echoed " + s.secret)
}
func (s leakingStore) Delete(context.Context, string) error {
	return errors.New("backend echoed " + s.secret)
}

func TestStoreErrorsDoNotLeakSecrets(t *testing.T) {
	secretValue := "backend-secret-XYZ"
	for _, command := range []string{"set", "status", "delete"} {
		stdin := io.Reader(strings.NewReader("input-secret\n"))
		opts, stdout, stderr := testOpts(leakingStore{secret: secretValue}, []string{command, "ref"}, stdin)
		err := run(context.Background(), opts)
		if err == nil {
			t.Fatalf("%s: expected error", command)
		}
		if strings.Contains(err.Error()+stdout.String()+stderr.String(), secretValue) {
			t.Fatalf("%s: backend secret leaked", command)
		}
	}
}

func TestSetFromTerminalHiddenInput(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	secretValue := "terminal-secret-hidden-abc"

	// *os.File is required for the terminal branch; use a temp file as stdin identity.
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte("ignored-because-ReadPassword"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	opts := Options{
		Args:   []string{"set", "term_ref"},
		Stdin:  f,
		Stdout: stdout,
		Stderr: stderr,
		NewStore: func(service string) (secret.Store, error) {
			return store, nil
		},
		IsTerminal: func(fd int) bool { return true },
		ReadPassword: func(fd int) ([]byte, error) {
			return []byte(secretValue), nil
		},
	}
	if err := run(ctx, opts); err != nil {
		t.Fatalf("terminal set: %v", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatal("secret leaked from terminal set path")
	}
	got, found, err := store.Get(ctx, "term_ref")
	if err != nil || !found || got != secretValue {
		t.Fatalf("stored=%q found=%v err=%v", got, found, err)
	}
	if !strings.Contains(stderr.String(), "Enter secret") {
		t.Fatalf("expected hidden-input prompt on stderr, got %q", stderr.String())
	}
}

func TestSetTerminalEmptyRejected(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	opts := Options{
		Args:   []string{"set", "term_empty"},
		Stdin:  f,
		Stdout: &bytes.Buffer{},
		Stderr: &bytes.Buffer{},
		NewStore: func(service string) (secret.Store, error) {
			return store, nil
		},
		IsTerminal:   func(fd int) bool { return true },
		ReadPassword: func(fd int) ([]byte, error) { return []byte("\n"), nil },
	}
	if err := run(ctx, opts); err == nil {
		t.Fatal("expected empty rejection")
	}
}

func TestConfigFlagMissingFile(t *testing.T) {
	store := secret.NewMemory()
	ctx := context.Background()
	opts, _, _ := testOpts(store, []string{"--config", "definitely-missing-config-xyz.yaml", "status", "x"}, nil)
	err := run(ctx, opts)
	if err == nil {
		t.Fatal("expected missing config error")
	}
}

func TestSanitizeCLIError(t *testing.T) {
	if got := sanitizeCLIError(nil); got != "" {
		t.Fatalf("nil => %q", got)
	}
	long := strings.Repeat("z", 600)
	if got := sanitizeCLIError(errors.New(long)); got != "operation failed" {
		t.Fatalf("long error => %q", got)
	}
	if got := sanitizeCLIError(errors.New("secret value is empty")); got != "secret value is empty" {
		t.Fatalf("short error => %q", got)
	}
}
