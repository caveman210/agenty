/**
 * @file internal/incident/factory.go
 * @brief Storage backend factory selected from configuration.
 * @details Called once at startup by app.New so the rest of the codebase never
 *          hard-codes a concrete Store implementation. Supports "memory" (default)
 *          and "sqlite" (using sqlitePath, defaulting to agenty.db).
 */
package incident

import (
	"fmt"
	"strings"
)

// NewStore builds a Store backend from a configuration name and optional SQLite path.
func NewStore(kind, sqlitePath string) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "memory":
		return NewMemoryStore(), nil
	case "sqlite":
		return NewSQLiteStore(sqlitePath)
	default:
		return nil, fmt.Errorf("unsupported store backend %q (supported: memory, sqlite)", kind)
	}
}
