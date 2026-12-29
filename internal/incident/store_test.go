package incident

import (
	"errors"
	"testing"

	"agenty/internal/models"
)

func TestTransitionMatrix(t *testing.T) {
	states := []models.IncidentState{
		models.StateOpen,
		models.StateAcknowledged,
		models.StateInvestigating,
		models.StateResolved,
		models.StateClosed,
	}

	// Build a fresh incident positioned at the given state.
	newAtState := func(t *testing.T, target models.IncidentState) (*MemoryStore, string) {
		t.Helper()
		s := NewMemoryStore()
		inc, err := s.Create(CreateInput{Title: "db down", Service: "api", Actor: "alice"})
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
			if _, err := s.Transition(inc.ID, next, "alice", "step"); err != nil {
				t.Fatalf("setup %s: %v", next, err)
			}
		}
		return s, inc.ID
	}

	for _, from := range states {
		for _, to := range states {
			wantOK := allowedTransitions[from][to]
			s, id := newAtState(t, from)
			_, err := s.Transition(id, to, "bob", "reason")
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
	s := NewMemoryStore()
	inc, err := s.Create(CreateInput{Title: "timeout spike", Service: "checkout"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inc, err = s.Transition(inc.ID, models.StateResolved, "alice", "fixed")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if inc.ResolvedAt == nil {
		t.Fatal("expected resolvedAt to be set")
	}

	if _, err := s.Transition(inc.ID, models.StateOpen, "alice", "   "); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation when reopening without note, got %v", err)
	}

	inc, err = s.Transition(inc.ID, models.StateOpen, "alice", "symptom returned")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if inc.ResolvedAt != nil {
		t.Fatal("expected resolvedAt to be cleared on reopen")
	}
}

func TestAuditIsAppendOnlyAndCopied(t *testing.T) {
	s := NewMemoryStore()
	inc, err := s.Create(CreateInput{Title: "oom kill", Service: "worker", Actor: "alice"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Assign(inc.ID, "bob", "alice", "paging owner"); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if _, err := s.Transition(inc.ID, models.StateAcknowledged, "bob", "looking"); err != nil {
		t.Fatalf("ack: %v", err)
	}

	entries, err := s.Audit(inc.ID)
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

	fresh, err := s.Audit(inc.ID)
	if err != nil {
		t.Fatalf("re-read audit: %v", err)
	}
	if fresh[0].Action != "created" || fresh[0].Actor != "alice" {
		t.Fatalf("stored audit entry was mutated: %+v", fresh[0])
	}
}
