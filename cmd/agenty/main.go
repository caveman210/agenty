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

	a, err := app.New(debug)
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
