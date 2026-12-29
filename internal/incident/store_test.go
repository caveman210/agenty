/**
 * @file internal/incident/store_test.go
 * @brief Unit tests for incident.Service lifecycle rules and MemoryStore.WithTx rollback.
 * @details Covers the full state-transition matrix, controlled reopen requiring a note
 *          and clearing resolvedAt, copy-safe append-only audit reads, and atomic
 *          rollback when a transaction returns an error.
 */
package incident

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenty/internal/models"
)

func TestTransitionMatrix(t *testing.T) {
	ctx := context.Background()
	states := []models.IncidentState{
		models.StateOpen,
		models.StateAcknowledged,
		models.StateInvestigating,
		models.StateResolved,
		models.StateClosed,
	}

	// Build a fresh incident positioned at the given state.
	newAtState := func(t *testing.T, target models.IncidentState) (*Service, string) {
		t.Helper()
		svc := NewService(NewMemoryStore())
		inc, err := svc.Create(ctx, CreateInput{Title: "db down", Service: "api", Actor: "alice"})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		var path []models.IncidentState
		switch target {
		case models.StateOpen:
		case models.StateAcknowledged:
			path = []models.IncidentState{models.StateAcknowledged}
		case models.StateInvestigating:
			path = []models.IncidentState{models.StateAcknowledged, models.StateInvestigating}
		case models.StateResolved:
			path = []models.IncidentState{models.StateResolved}
		case models.StateClosed:
			path = []models.IncidentState{models.StateResolved, models.StateClosed}
		}
		for _, next := range path {
			if _, err := svc.Transition(ctx, inc.ID, next, "alice", "step"); err != nil {
				t.Fatalf("setup %s: %v", next, err)
			}
		}
		return svc, inc.ID
	}

	for _, from := range states {
		for _, to := range states {
			wantOK := allowedTransitions[from][to]
			svc, id := newAtState(t, from)
			_, err := svc.Transition(ctx, id, to, "bob", "reason")
			if wantOK && err != nil {
				t.Errorf("%s -> %s: expected ok, got %v", from, to, err)
			}
			if !wantOK && !errors.Is(err, ErrInvalidTransition) {
				t.Errorf("%s -> %s: expected ErrInvalidTransition, got %v", from, to, err)
			}
		}
	}
}

func TestReopenRequiresNoteAndClearsResolvedAt(t *testing.T) {
	ctx := context.Background()
	svc := NewService(NewMemoryStore())
	inc, err := svc.Create(ctx, CreateInput{Title: "timeout spike", Service: "checkout"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inc, err = svc.Transition(ctx, inc.ID, models.StateResolved, "alice", "fixed")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if inc.ResolvedAt == nil {
		t.Fatal("expected resolvedAt to be set")
	}

	if _, err := svc.Transition(ctx, inc.ID, models.StateOpen, "alice", "   "); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation when reopening without note, got %v", err)
	}

	inc, err = svc.Transition(ctx, inc.ID, models.StateOpen, "alice", "symptom returned")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if inc.ResolvedAt != nil {
		t.Fatal("expected resolvedAt to be cleared on reopen")
	}
}

func TestAuditIsAppendOnlyAndCopied(t *testing.T) {
	ctx := context.Background()
	svc := NewService(NewMemoryStore())
	inc, err := svc.Create(ctx, CreateInput{Title: "oom kill", Service: "worker", Actor: "alice"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.Assign(ctx, inc.ID, "bob", "alice", "paging owner"); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if _, err := svc.Transition(ctx, inc.ID, models.StateAcknowledged, "bob", "looking"); err != nil {
		t.Fatalf("ack: %v", err)
	}

	entries, err := svc.Audit(ctx, inc.ID)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 audit entries, got %d", len(entries))
	}
	if entries[0].Action != "created" || entries[1].Action != "assigned" || entries[2].Action != "acknowledged" {
		t.Fatalf("unexpected audit actions: %+v", entries)
	}

	// Mutating the returned slice must not alter stored audit entries.
	entries[0].Action = "tampered"
	entries[0].Actor = "mallory"

	fresh, err := svc.Audit(ctx, inc.ID)
	if err != nil {
		t.Fatalf("re-read audit: %v", err)
	}
	if fresh[0].Action != "created" || fresh[0].Actor != "alice" {
		t.Fatalf("stored audit entry was mutated: %+v", fresh[0])
	}
}

func TestMemoryStoreWithTxRollback(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	now := time.Now().UTC()

	err := store.Create(ctx, &models.Incident{
		ID:        "inc-1",
		Title:     "initial",
		Service:   "api",
		State:     models.StateOpen,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("seed create: %v", err)
	}

	sentinel := errors.New("simulated failure")
	err = store.WithTx(ctx, func(tx Store) error {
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
		t.Fatalf("expected sentinel error, got %v", err)
	}

	got, err := store.Get(ctx, "inc-1")
	if err != nil {
		t.Fatalf("get after rollback: %v", err)
	}
	if got.State != models.StateOpen {
		t.Fatalf("expected state to remain open after rollback, got %s", got.State)
	}
	audits, err := store.ListAudit(ctx, "inc-1")
	if err != nil {
		t.Fatalf("list audit after rollback: %v", err)
	}
	if len(audits) != 0 {
		t.Fatalf("expected 0 audit entries after rollback, got %d", len(audits))
	}
}
