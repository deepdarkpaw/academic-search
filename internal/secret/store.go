// Package secret stores credential material behind opaque references.
package secret

import (
	"context"
	"errors"
	"sync"
	"unicode/utf8"

	"academic-search/internal/apperr"

	"github.com/zalando/go-keyring"
)

// maxSecretBytes is the largest secret payload accepted by any Store.
const maxSecretBytes = 1 << 20 // 1 MiB

// Store is the credential reference interface used by the application.
type Store interface {
	Get(ctx context.Context, ref string) (string, bool, error)
	Set(ctx context.Context, ref, value string) error
	Delete(ctx context.Context, ref string) error
}

// Package-level keyring adapters are overridable in tests to avoid OS interaction.
var (
	keyringGet    = keyring.Get
	keyringSet    = keyring.Set
	keyringDelete = keyring.Delete
)

// KeyringStore persists secrets in the operating system keyring.
// The service name is unexported and fixed at construction.
type KeyringStore struct {
	service string
}

// NewKeyring creates a keyring-backed store for the given non-empty service name.
func NewKeyring(service string) (*KeyringStore, error) {
	if service == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "keyring service is required")
	}
	return &KeyringStore{service: service}, nil
}

// Get loads the secret identified by ref.
// A missing secret returns found=false with a nil error.
func (s *KeyringStore) Get(ctx context.Context, ref string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if err := validateRef(ref); err != nil {
		return "", false, err
	}

	value, err := keyringGet(s.service, ref)
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return "", false, nil
		}
		return "", false, apperr.Wrap(apperr.CodeStorage, "get secret from keyring", sanitizeKeyringErr(err))
	}
	return value, true, nil
}

// Set stores value under ref. Value must be non-empty and at most 1 MiB.
func (s *KeyringStore) Set(ctx context.Context, ref, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}
	if err := validateValue(value); err != nil {
		return err
	}

	if err := keyringSet(s.service, ref, value); err != nil {
		return apperr.Wrap(apperr.CodeStorage, "set secret in keyring", sanitizeKeyringErr(err))
	}
	return nil
}

// Delete removes the secret identified by ref.
// Missing secrets are treated as success.
func (s *KeyringStore) Delete(ctx context.Context, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}

	if err := keyringDelete(s.service, ref); err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return nil
		}
		return apperr.Wrap(apperr.CodeStorage, "delete secret from keyring", sanitizeKeyringErr(err))
	}
	return nil
}

// MemoryStore is a thread-safe in-process credential store for tests and ephemeral use.
type MemoryStore struct {
	mu   sync.RWMutex
	data map[string]string
}

// NewMemory creates an empty in-memory Store.
func NewMemory() *MemoryStore {
	return &MemoryStore{data: make(map[string]string)}
}

// Get loads the secret identified by ref.
func (s *MemoryStore) Get(ctx context.Context, ref string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if err := validateRef(ref); err != nil {
		return "", false, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.data[ref]
	if !ok {
		return "", false, nil
	}
	return value, true, nil
}

// Set stores value under ref.
func (s *MemoryStore) Set(ctx context.Context, ref, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}
	if err := validateValue(value); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[ref] = value
	return nil
}

// Delete removes the secret identified by ref. Missing secrets succeed.
func (s *MemoryStore) Delete(ctx context.Context, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, ref)
	return nil
}

func validateRef(ref string) error {
	if ref == "" {
		return apperr.New(apperr.CodeInvalidArgument, "secret ref is required")
	}
	return nil
}

func validateValue(value string) error {
	if value == "" {
		return apperr.New(apperr.CodeInvalidArgument, "secret value is required")
	}
	if len(value) > maxSecretBytes {
		return apperr.New(apperr.CodeInvalidArgument, "secret value exceeds 1MB limit")
	}
	return nil
}

// sanitizeKeyringErr ensures library errors never surface secret material.
// Known sentinel errors are preserved by type; other errors are reduced to a short class string.
func sanitizeKeyringErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, keyring.ErrNotFound) {
		return keyring.ErrNotFound
	}
	if errors.Is(err, keyring.ErrSetDataTooBig) {
		return keyring.ErrSetDataTooBig
	}
	if errors.Is(err, keyring.ErrUnsupportedPlatform) {
		return keyring.ErrUnsupportedPlatform
	}
	// Drop free-form library text that might echo secret-bearing input.
	msg := err.Error()
	if !utf8.ValidString(msg) || len(msg) > 256 {
		return errors.New("keyring operation failed")
	}
	return errors.New("keyring operation failed")
}
