/**
 * @file app/app.go
 * @brief Application bootstrap and HTTP server lifecycle management.
 * @details Configures structured logging (slog), instantiates the storage backend
 *          via incident.NewStore, mounts api.NewRouter, and handles graceful
 *          SIGINT/SIGTERM shutdown.
 *          Wiring: cmd/agenty -> app.New() -> incident.NewStore() -> api.NewRouter().
 */
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agenty/internal/api"
	"agenty/internal/incident"
)

const defaultPort = 8080

// App holds application dependencies and manages the HTTP server lifecycle.
type App struct {
	Server *http.Server
}

// New creates a new App configured with logging, storage, and the HTTP router.
func New(debug bool, storeKind string) (*App, error) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	if storeKind == "" {
		storeKind = "memory"
	}
	store, err := incident.NewStore(storeKind)
	if err != nil {
		return nil, err
	}
	slog.Info("store initialized", "backend", storeKind)

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", defaultPort),
		Handler:      api.NewRouter(store),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	return &App{Server: srv}, nil
}

// Run starts the HTTP server and blocks until a shutdown signal is received.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		slog.Info("server starting", "addr", a.Server.Addr)
		if err := a.Server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutting down...")
	case err := <-errCh:
		return fmt.Errorf("server error: %w", err)
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := a.Server.Shutdown(shutdownCtx); err != nil {
		slog.Error("server shutdown error", "error", err)
	}

	slog.Info("shutdown complete")
	return nil
}
