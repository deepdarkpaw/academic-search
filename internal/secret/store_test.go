package secret_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"academic-search/internal/apperr"
	"academic-search/internal/secret"

	"github.com/zalando/go-keyring"
)

func TestMemoryCRUD(t *testing.T) {
	t.Parallel()
	store := secret.NewMemory()
	ctx := context.Background()

	if _, found, err := store.Get(ctx, "missing"); err != nil || found {
		t.Fatalf("Get missing: found=%v err=%v", found, err)
	}
	if err := store.Delete(ctx, "missing"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}

	if err := store.Set(ctx, "api-key", "super-secret-value"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, found, err := store.Get(ctx, "api-key")
	if err != nil || !found || got != "super-secret-value" {
		t.Fatalf("Get after set: got=%q found=%v err=%v", got, found, err)
	}

	if err := store.Set(ctx, "api-key", "rotated"); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	got, found, err = store.Get(ctx, "api-key")
	if err != nil || !found || got != "rotated" {
		t.Fatalf("Get after overwrite: got=%q found=%v err=%v", got, found, err)
	}

	if err := store.Delete(ctx, "api-key"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, found, err := store.Get(ctx, "api-key"); err != nil || found {
		t.Fatalf("Get after delete: found=%v err=%v", found, err)
	}
	// Idempotent delete.
	if err := store.Delete(ctx, "api-key"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func TestMemoryValidation(t *testing.T) {
	t.Parallel()
	store := secret.NewMemory()
	ctx := context.Background()

	if err := store.Set(ctx, "", "v"); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty ref Set: %v", err)
	}
	if _, _, err := store.Get(ctx, ""); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty ref Get: %v", err)
	}
	if err := store.Delete(ctx, ""); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty ref Delete: %v", err)
	}
	if err := store.Set(ctx, "ref", ""); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty value: %v", err)
	}
	tooBig := strings.Repeat("a", (1<<20)+1)
	if err := store.Set(ctx, "ref", tooBig); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("oversize value: %v", err)
	}
	// Exactly 1MB is allowed.
	exact := strings.Repeat("b", 1<<20)
	if err := store.Set(ctx, "big", exact); err != nil {
		t.Fatalf("exact 1MB: %v", err)
	}
}

func TestMemoryCancel(t *testing.T) {
	t.Parallel()
	store := secret.NewMemory()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := store.Set(ctx, "r", "v"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set canceled: %v", err)
	}
	if _, _, err := store.Get(ctx, "r"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get canceled: %v", err)
	}
	if err := store.Delete(ctx, "r"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete canceled: %v", err)
	}
}

func TestMemoryConcurrency(t *testing.T) {
	t.Parallel()
	store := secret.NewMemory()
	ctx := context.Background()
	const workers = 32
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			ref := fmt.Sprintf("ref-%d", i%8)
			val := fmt.Sprintf("val-%d", i)
			if err := store.Set(ctx, ref, val); err != nil {
				t.Errorf("Set: %v", err)
				return
			}
			if _, _, err := store.Get(ctx, ref); err != nil {
				t.Errorf("Get: %v", err)
				return
			}
			if i%3 == 0 {
				if err := store.Delete(ctx, ref); err != nil {
					t.Errorf("Delete: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestNewKeyringRequiresService(t *testing.T) {
	t.Parallel()
	if _, err := secret.NewKeyring(""); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty service: %v", err)
	}
}

func TestKeyringWithMock(t *testing.T) {
	// MockInit replaces the process-wide keyring provider; keep sequential.
	keyring.MockInit()

	store, err := secret.NewKeyring("academic-search-test")
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	ctx := context.Background()
	const secretValue = "token-should-not-leak"

	if _, found, err := store.Get(ctx, "missing-ref"); err != nil || found {
		t.Fatalf("Get missing: found=%v err=%v", found, err)
	}
	if err := store.Delete(ctx, "missing-ref"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}

	if err := store.Set(ctx, "ieee-key", secretValue); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, found, err := store.Get(ctx, "ieee-key")
	if err != nil || !found || got != secretValue {
		t.Fatalf("Get: got=%q found=%v err=%v", got, found, err)
	}
	if err := store.Delete(ctx, "ieee-key"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, found, err := store.Get(ctx, "ieee-key"); err != nil || found {
		t.Fatalf("Get after delete: found=%v err=%v", found, err)
	}

	// Validation still applies.
	if err := store.Set(ctx, "", "x"); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty ref: %v", err)
	}
	if err := store.Set(ctx, "r", ""); err == nil || apperr.CodeOf(err) != apperr.CodeInvalidArgument {
		t.Fatalf("empty value: %v", err)
	}

	// Cancel before OS/mock call.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.Set(cctx, "r", "v"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Set: %v", err)
	}
}

func TestKeyringErrorNeverIncludesSecret(t *testing.T) {
	keyring.MockInitWithError(errors.New("backend failed while handling SUPER_SECRET_TOKEN_XYZ"))

	store, err := secret.NewKeyring("academic-search-test")
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	ctx := context.Background()
	const secretValue = "SUPER_SECRET_TOKEN_XYZ"

	err = store.Set(ctx, "ref", secretValue)
	if err == nil {
		t.Fatal("expected storage error")
	}
	if apperr.CodeOf(err) != apperr.CodeStorage {
		t.Fatalf("code=%q", apperr.CodeOf(err))
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("error leaked secret value: %v", err)
	}
	if strings.Contains(err.Error(), "SUPER_SECRET") {
		t.Fatalf("error leaked secret fragment: %v", err)
	}

	_, _, err = store.Get(ctx, "ref")
	if err == nil {
		t.Fatal("expected get error")
	}
	if strings.Contains(err.Error(), secretValue) || strings.Contains(err.Error(), "SUPER_SECRET") {
		t.Fatalf("get error leaked secret: %v", err)
	}

	err = store.Delete(ctx, "ref")
	if err == nil {
		t.Fatal("expected delete error")
	}
	if strings.Contains(err.Error(), secretValue) || strings.Contains(err.Error(), "SUPER_SECRET") {
		t.Fatalf("delete error leaked secret: %v", err)
	}
}

func TestMemoryErrorsDoNotIncludeSecret(t *testing.T) {
	t.Parallel()
	store := secret.NewMemory()
	ctx := context.Background()
	const secretValue = "MEMORY_SECRET_SHOULD_NOT_APPEAR"
	// Validation errors must not echo the value.
	err := store.Set(ctx, "r", strings.Repeat(secretValue, 100000)) // oversize
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("validation error leaked secret: %v", err)
	}
}
