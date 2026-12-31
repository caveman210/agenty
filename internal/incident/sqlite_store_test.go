/**
 * @file internal/incident/sqlite_store_test.go
 * @brief Integration tests for SQLiteStore CRUD, filters, transactions, and persistence.
 */
package incident

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agenty/internal/models"
)

func newTestSQLiteStore(t *testing.T) (*SQLiteStore, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store, dbPath
}

func TestSQLiteStoreCRUDAndFilters(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestSQLiteStore(t)
	base := time.Now().UTC().Truncate(time.Nanosecond)

	inc1 := &models.Incident{
		ID:        "inc-1",
		Title:     "first",
		Service:   "api",
		State:     models.StateOpen,
		CreatedAt: base,
		UpdatedAt: base,
	}
	inc2 := &models.Incident{
		ID:        "inc-2",
		Title:     "second",
		Service:   "worker",
		State:     models.StateResolved,
		CreatedAt: base.Add(time.Second),
		UpdatedAt: base.Add(time.Second),
		ResolvedAt: func() *time.Time {
			rt := base.Add(time.Second)
			return &rt
		}(),
	}

	if err := store.Create(ctx, inc1); err != nil {
		t.Fatalf("create inc1: %v", err)
	}
	if err := store.Create(ctx, inc2); err != nil {
		t.Fatalf("create inc2: %v", err)
	}
	if err := store.Create(ctx, inc1); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate create expected ErrAlreadyExists, got %v", err)
	}

	got, err := store.Get(ctx, "inc-2")
	if err != nil {
		t.Fatalf("get inc2: %v", err)
	}
	if got.ResolvedAt == nil || !got.ResolvedAt.Equal(*inc2.ResolvedAt) {
		t.Fatalf("resolvedAt mismatch: got %v, want %v", got.ResolvedAt, inc2.ResolvedAt)
	}
	if _, err := store.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get expected ErrNotFound, got %v", err)
	}

	all, err := store.List(ctx, ListFilter{})
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 2 || all[0].ID != "inc-2" || all[1].ID != "inc-1" {
		t.Fatalf("expected newest-first [inc-2, inc-1], got %+v", all)
	}

	filtered, err := store.List(ctx, ListFilter{State: models.StateResolved, Service: "worker"})
	if err != nil {
		t.Fatalf("list filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].ID != "inc-2" {
		t.Fatalf("unexpected filtered result: %+v", filtered)
	}

	inc1.Assignee = "bob"
	inc1.State = models.StateAcknowledged
	if err := store.Update(ctx, inc1); err != nil {
		t.Fatalf("update inc1: %v", err)
	}
	updated, err := store.Get(ctx, "inc-1")
	if err != nil {
		t.Fatalf("get updated inc1: %v", err)
	}
	if updated.Assignee != "bob" || updated.State != models.StateAcknowledged {
		t.Fatalf("unexpected updated inc1: %+v", updated)
	}
}

func TestSQLiteStoreWithTxCommitAndRollback(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestSQLiteStore(t)
	now := time.Now().UTC()

	if err := store.Create(ctx, &models.Incident{
		ID:        "inc-1",
		Title:     "tx test",
		Service:   "api",
		State:     models.StateOpen,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed create: %v", err)
	}

	// Rollback must discard both update and audit append.
	sentinel := errors.New("boom")
	err := store.WithTx(ctx, func(tx Store) error {
		inc, err := tx.Get(ctx, "inc-1")
		if err != nil {
			return err
		}
		inc.State = models.StateResolved
		if err := tx.Update(ctx, inc); err != nil {
			return err
		}
		if err := tx.AppendAudit(ctx, &models.AuditEntry{
			ID:         "aud-1",
			IncidentID: "inc-1",
			Action:     "resolved",
			Actor:      "alice",
			Timestamp:  now,
		}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel, got %v", err)
	}

	got, err := store.Get(ctx, "inc-1")
	if err != nil {
		t.Fatalf("get after rollback: %v", err)
	}
	if got.State != models.StateOpen {
		t.Fatalf("expected open after rollback, got %s", got.State)
	}
	audits, err := store.ListAudit(ctx, "inc-1")
	if err != nil {
		t.Fatalf("list audit after rollback: %v", err)
	}
	if len(audits) != 0 {
		t.Fatalf("expected 0 audits after rollback, got %d", len(audits))
	}

	// AppendAudit for missing incident returns ErrNotFound.
	if err := store.AppendAudit(ctx, &models.AuditEntry{
		ID:         "aud-missing",
		IncidentID: "does-not-exist",
		Action:     "created",
		Actor:      "alice",
		Timestamp:  now,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing incident audit, got %v", err)
	}
}

func TestSQLiteStorePersistenceAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "persist.db")

	// Session 1: create and transition an incident.
	s1, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("open s1: %v", err)
	}
	svc1 := NewService(s1)
	inc1, err := svc1.Create(ctx, CreateInput{Title: "before restart", Service: "api", Actor: "alice"})
	if err != nil {
		t.Fatalf("create inc1: %v", err)
	}
	if !strings.HasPrefix(inc1.ID, "inc-") {
		t.Fatalf("expected inc- prefix, got %q", inc1.ID)
	}
	if _, err := svc1.Transition(ctx, inc1.ID, models.StateAcknowledged, "bob", "ack"); err != nil {
		t.Fatalf("ack inc1: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close s1: %v", err)
	}

	// Session 2: reopen and verify previous state + audit survive and new IDs do not collide.
	s2, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("open s2: %v", err)
	}
	defer s2.Close()

	svc2 := NewService(s2)
	got, err := svc2.Get(ctx, inc1.ID)
	if err != nil {
		t.Fatalf("get inc1 after reopen: %v", err)
	}
	if got.State != models.StateAcknowledged {
		t.Fatalf("expected acknowledged after reopen, got %s", got.State)
	}
	entries, err := svc2.Audit(ctx, inc1.ID)
	if err != nil {
		t.Fatalf("audit inc1 after reopen: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 audit entries after reopen, got %d", len(entries))
	}

	inc2, err := svc2.Create(ctx, CreateInput{Title: "after restart", Service: "api", Actor: "carol"})
	if err != nil {
		t.Fatalf("create inc2 after reopen: %v", err)
	}
	if inc2.ID == inc1.ID {
		t.Fatalf("expected distinct ID after reopen, both got %s", inc2.ID)
	}
}
