/**
 * @file cmd/agenty/main.go
 * @brief Process entrypoint for the Agenty server.
 * @details Reads environment variables (DEBUG, AGENTY_STORE, AGENTY_SQLITE_PATH), delegates wiring
 *          and lifecycle to app.New / App.Run, and maps errors to exit code 1.
 *          Wiring: main() -> run() -> app.New() -> App.Run().
 */
package main

import (
	"context"
	"log/slog"
	"os"

	"agenty/app"
)

func main() {
	os.Exit(run())
}

func run() int {
	// Enable debug logging when DEBUG env var is set.
	debug := os.Getenv("DEBUG") != ""
	storeKind := os.Getenv("AGENTY_STORE")
	sqlitePath := os.Getenv("AGENTY_SQLITE_PATH")

	a, err := app.New(debug, storeKind, sqlitePath)
	if err != nil {
		slog.Error("failed to initialize app", "error", err)
		return 1
	}

	if err := a.Run(context.Background()); err != nil {
		slog.Error("application error", "error", err)
		return 1
	}

	return 0
}
