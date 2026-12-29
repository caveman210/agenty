/**
 * @file internal/incident/factory_test.go
 * @brief Unit tests for incident.NewStore backend selection and rejection.
 */
package incident

import "testing"

func TestNewStore(t *testing.T) {
	for _, kind := range []string{"", "memory", " MEMORY "} {
		store, err := NewStore(kind)
		if err != nil {
			t.Fatalf("NewStore(%q) unexpected error: %v", kind, err)
		}
		if store == nil {
			t.Fatalf("NewStore(%q) returned nil store", kind)
		}
	}

	for _, kind := range []string{"sqlite", "postgres", "redis"} {
		if _, err := NewStore(kind); err == nil {
			t.Fatalf("NewStore(%q) expected error, got nil", kind)
		}
	}
}
