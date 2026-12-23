// Package secrets is the credential boundary of docs/schema-v1.md §4:
// the few values that must never reach the database, the logs or a
// backup (cloud-drive cookies/tokens, media-server tokens, the ASSRT
// token) live behind this interface in the system credential store
// (iOS Keychain, Android Keystore-encrypted storage). The desktop
// stores pan credentials in a plaintext JSON file; mobile does not
// copy that.
//
// This package stays free of the MyGo import on purpose: the
// android/ios CGO_ENABLED=0 cross-compile of ./internal/... cannot
// link MyGo's mobile glue (docs/phase0.md #5, the same reason the
// main package is excluded). The host registers the MyGo-backed
// store from package main via RegisterPlatform; everything else
// depends only on Store.
package secrets

import (
	"errors"
	"sync"
)

// Store is the minimal credential-store surface. Values are opaque
// strings; keys follow the schema-v1 §4 conventions
// ("pan.quark.cookie", "pan.ali.refresh_token", ...).
type Store interface {
	// Get returns the value stored under key; found is false when
	// the key has no value.
	Get(key string) (value string, found bool, err error)
	// Set stores value under key, replacing any previous value.
	Set(key, value string) error
	// Delete removes key. Deleting a missing key is not an error.
	Delete(key string) error
}

// ErrUnavailable reports that no system credential store is wired
// (no platform registration, or the platform has none). Callers
// degrade to Memory for the run; credentials then last only until
// the process exits.
var ErrUnavailable = errors.New("secrets: system credential store unavailable")

// Memory is an in-process Store for tests and as the degraded
// fallback when the platform store cannot be reached. It never
// touches disk.
type Memory struct {
	mu     sync.RWMutex
	values map[string]string
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory { return &Memory{values: map[string]string{}} }

func (m *Memory) Get(key string) (string, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	value, found := m.values[key]
	return value, found, nil
}

func (m *Memory) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[key] = value
	return nil
}

func (m *Memory) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}

// Unavailable is a Store with no backing credential store: every
// operation fails with ErrUnavailable.
type Unavailable struct{}

func (Unavailable) Get(string) (string, bool, error) { return "", false, ErrUnavailable }
func (Unavailable) Set(string, string) error         { return ErrUnavailable }
func (Unavailable) Delete(string) error              { return ErrUnavailable }

var (
	platformMu      sync.RWMutex
	platformFactory func() Store
)

// RegisterPlatform installs the host's credential store factory.
// Package main calls it once at startup with the MyGo-backed store;
// later calls replace it.
func RegisterPlatform(factory func() Store) {
	platformMu.Lock()
	defer platformMu.Unlock()
	platformFactory = factory
}

// Platform returns the registered platform store, or Unavailable
// when none was registered (tests, desktop dev runs).
func Platform() Store {
	platformMu.RLock()
	factory := platformFactory
	platformMu.RUnlock()
	if factory == nil {
		return Unavailable{}
	}
	if store := factory(); store != nil {
		return store
	}
	return Unavailable{}
}
