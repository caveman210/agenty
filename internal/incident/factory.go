/**
 * @file internal/incident/factory.go
 * @brief Storage backend factory selected from configuration.
 * @details Called once at startup by app.New so the rest of the codebase never
 *          hard-codes a concrete Store implementation. Currently supports only "memory".
 */
package incident

import (
	"fmt"
	"strings"
)

// NewStore builds a Store backend from a configuration name.
func NewStore(kind string) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "memory":
		return NewMemoryStore(), nil
	default:
		return nil, fmt.Errorf("unsupported store backend %q (supported: memory)", kind)
	}
}
