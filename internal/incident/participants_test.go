/**
 * @file internal/incident/participants_test.go
 * @brief Shared tests for multi-role participants across MemoryStore and SQLiteStore.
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

func runParticipantStoreTests(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()
	ctx := context.Background()

	t.Run("roles_assignee_sync_and_audit", func(t *testing.T) {
		svc := NewService(newStore(t))
		inc, err := svc.Create(ctx, CreateInput{Title: "api outage", Service: "api", Actor: "reporter-1"})
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Add initial assignee and verify Incident.Assignee stays in sync.
		p1, err := svc.AddParticipant(ctx, inc.ID, "alice", models.RoleAssignee, "lead", "primary")
		if err != nil {
			t.Fatalf("add assignee alice: %v", err)
		}
		if !strings.HasPrefix(p1.ID, "prt-") {
			t.Fatalf("expected prt- prefix, got %q", p1.ID)
		}
		got, _ := svc.Get(ctx, inc.ID)
		if got.Assignee != "alice" {
			t.Fatalf("expected Incident.Assignee=alice, got %q", got.Assignee)
		}

		// Duplicate (identity, role) returns ErrAlreadyExists.
		if _, err := svc.AddParticipant(ctx, inc.ID, "alice", models.RoleAssignee, "lead", ""); !errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("expected ErrAlreadyExists for duplicate assignee, got %v", err)
		}

		// Adding a second assignee replaces the first and updates Incident.Assignee.
		p2, err := svc.AddParticipant(ctx, inc.ID, "bob", models.RoleAssignee, "lead", "handoff")
		if err != nil {
			t.Fatalf("replace assignee bob: %v", err)
		}
		got, _ = svc.Get(ctx, inc.ID)
		if got.Assignee != "bob" {
			t.Fatalf("expected Incident.Assignee=bob, got %q", got.Assignee)
		}

		// Multiple co-programmers and evaluators (including AI agents) are allowed.
		if _, err := svc.AddParticipant(ctx, inc.ID, "agent:codex", models.RoleCoProgrammer, "bob", "triage helper"); err != nil {
			t.Fatalf("add AI co-programmer: %v", err)
		}
		if _, err := svc.AddParticipant(ctx, inc.ID, "carol", models.RoleCoProgrammer, "bob", "pairing"); err != nil {
			t.Fatalf("add human co-programmer: %v", err)
		}
		if _, err := svc.AddParticipant(ctx, inc.ID, "agent:eval-1", models.RoleEvaluator, "bob", "checks"); err != nil {
			t.Fatalf("add AI evaluator: %v", err)
		}

		// Invalid role and empty identity return ErrValidation.
		if _, err := svc.AddParticipant(ctx, inc.ID, "dave", models.ParticipantRole("wizard"), "bob", ""); !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid role, got %v", err)
		}
		if _, err := svc.AddParticipant(ctx, inc.ID, "  ", models.RoleMaintainer, "bob", ""); !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation for empty identity, got %v", err)
		}

		list, err := svc.ListParticipants(ctx, inc.ID)
		if err != nil {
			t.Fatalf("list participants: %v", err)
		}
		if len(list) != 4 {
			t.Fatalf("expected 4 active participants, got %d: %+v", len(list), list)
		}

		// Removing active assignee clears Incident.Assignee.
		if err := svc.RemoveParticipant(ctx, inc.ID, p2.ID, "lead", "off shift"); err != nil {
			t.Fatalf("remove assignee bob: %v", err)
		}
		got, _ = svc.Get(ctx, inc.ID)
		if got.Assignee != "" {
			t.Fatalf("expected cleared Incident.Assignee, got %q", got.Assignee)
		}
		if err := svc.RemoveParticipant(ctx, inc.ID, p2.ID, "lead", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound removing already-removed participant, got %v", err)
		}

		// /assign keeps participants table and Incident.Assignee in sync.
		assigned, err := svc.Assign(ctx, inc.ID, "erin", "lead", "paging")
		if err != nil {
			t.Fatalf("assign erin: %v", err)
		}
		if assigned.Assignee != "erin" {
			t.Fatalf("expected assignee erin, got %q", assigned.Assignee)
		}

		audits, err := svc.Audit(ctx, inc.ID)
		if err != nil {
			t.Fatalf("audit: %v", err)
		}
		var added, removed int
		for _, a := range audits {
			if a.Action == "participant_added" {
				added++
			} else if a.Action == "participant_removed" {
				removed++
			}
		}
		if added != 5 || removed != 2 {
			t.Fatalf("unexpected participant audit counts: added=%d removed=%d", added, removed)
		}
	})

	t.Run("with_tx_rollback", func(t *testing.T) {
		store := newStore(t)
		now := time.Now().UTC()
		if err := store.Create(ctx, &models.Incident{
			ID:        "inc-tx",
			Title:     "tx",
			Service:   "api",
			State:     models.StateOpen,
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatalf("seed create: %v", err)
		}

		sentinel := errors.New("rollback")
		err := store.WithTx(ctx, func(tx Store) error {
			if err := tx.AddParticipant(ctx, &models.Participant{
				ID:         "prt-1",
				IncidentID: "inc-tx",
				Identity:   "agent:helper",
				Role:       models.RoleCoProgrammer,
				AddedAt:    now,
				AddedBy:    "alice",
			}); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected sentinel, got %v", err)
		}

		list, err := store.ListParticipants(ctx, "inc-tx")
		if err != nil {
			t.Fatalf("list after rollback: %v", err)
		}
		if len(list) != 0 {
			t.Fatalf("expected 0 participants after rollback, got %d", len(list))
		}
	})
}

func TestParticipantsMemoryStore(t *testing.T) {
	runParticipantStoreTests(t, func(t *testing.T) Store {
		return NewMemoryStore()
	})
}

func TestParticipantsSQLiteStore(t *testing.T) {
	runParticipantStoreTests(t, func(t *testing.T) Store {
		store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "participants.db"))
		if err != nil {
			t.Fatalf("NewSQLiteStore: %v", err)
		}
		t.Cleanup(func() {
			_ = store.Close()
		})
		return store
	})
}
