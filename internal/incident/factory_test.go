/**
 * @file internal/incident/factory_test.go
 * @brief Unit tests for incident.NewStore backend selection and rejection.
 */
package incident

import (
	"io"
	"path/filepath"
	"testing"
)

func TestNewStore(t *testing.T) {
	for _, kind := range []string{"", "memory", " MEMORY "} {
		store, err := NewStore(kind, "")
		if err != nil {
			t.Fatalf("NewStore(%q) unexpected error: %v", kind, err)
		}
		if store == nil {
			t.Fatalf("NewStore(%q) returned nil store", kind)
		}
	}

	dbPath := filepath.Join(t.TempDir(), "factory.db")
	store, err := NewStore("sqlite", dbPath)
	if err != nil {
		t.Fatalf("NewStore(sqlite) unexpected error: %v", err)
	}
	if store == nil {
		t.Fatal("NewStore(sqlite) returned nil store")
	}
	if closer, ok := store.(io.Closer); ok {
		if err := closer.Close(); err != nil {
			t.Fatalf("close sqlite store: %v", err)
		}
	}

	for _, kind := range []string{"postgres", "redis"} {
		if _, err := NewStore(kind, ""); err == nil {
			t.Fatalf("NewStore(%q) expected error, got nil", kind)
		}
	}
}
