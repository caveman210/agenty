/**
 * @file internal/incident/service.go
 * @brief Incident lifecycle business logic and atomic audit recording.
 * @details Keeps state-machine rules, input validation, ID generation, and audit
 *          entry creation out of the storage layer. Every mutating call wraps its
 *          reads, validation, update, and AppendAudit inside Store.WithTx so state
 *          and audit history remain all-or-nothing.
 *          Wiring: api.IncidentHandler -> incident.Service -> incident.Store (WithTx).
 */
package incident

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"agenty/internal/models"
)

// --- Lifecycle rules and input ---

// allowedTransitions defines the legal incident lifecycle state graph.
var allowedTransitions = map[models.IncidentState]map[models.IncidentState]bool{
	models.StateOpen: {
		models.StateAcknowledged:  true,
		models.StateInvestigating: true,
		models.StateResolved:      true,
	},
	models.StateAcknowledged: {
		models.StateInvestigating: true,
		models.StateResolved:      true,
	},
	models.StateInvestigating: {
		models.StateResolved: true,
	},
	models.StateResolved: {
		models.StateClosed: true,
		models.StateOpen:   true,
	},
	models.StateClosed: {
		models.StateOpen: true,
	},
}

// CreateInput holds caller-supplied fields used to create an incident.
type CreateInput struct {
	Title         string
	Description   string
	Service       string
	Env           string
	Severity      string
	CauseCategory string
	ActionRec     string
	Actor         string
}

// --- Service constructor and use cases ---

// Service enforces incident lifecycle rules and writes audit entries atomically via Store.WithTx.
type Service struct {
	store Store
}

// NewService creates a Service backed by the given Store.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Create validates input, stores a new open incident, and records a creation audit entry atomically.
func (s *Service) Create(ctx context.Context, in CreateInput) (models.Incident, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return models.Incident{}, fmt.Errorf("%w: title is required", ErrValidation)
	}
	service := strings.TrimSpace(in.Service)
	if service == "" {
		service = "unknown"
	}
	actor := normalizeActor(in.Actor)
	now := time.Now().UTC()

	id, err := randomID("inc")
	if err != nil {
		return models.Incident{}, fmt.Errorf("generate incident id: %w", err)
	}

	inc := models.Incident{
		ID:            id,
		Title:         title,
		Description:   strings.TrimSpace(in.Description),
		Service:       service,
		Env:           strings.TrimSpace(in.Env),
		Severity:      strings.TrimSpace(in.Severity),
		CauseCategory: strings.TrimSpace(in.CauseCategory),
		ActionRec:     strings.TrimSpace(in.ActionRec),
		State:         models.StateOpen,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	err = s.store.WithTx(ctx, func(tx Store) error {
		if err := tx.Create(ctx, &inc); err != nil {
			return err
		}
		entry, err := s.newAudit(inc.ID, "created", actor, "", models.StateOpen, inc.Title, now)
		if err != nil {
			return err
		}
		return tx.AppendAudit(ctx, entry)
	})
	if err != nil {
		return models.Incident{}, err
	}
	return cloneIncident(inc), nil
}

// Get returns the incident with the given ID.
func (s *Service) Get(ctx context.Context, id string) (models.Incident, error) {
	inc, err := s.store.Get(ctx, id)
	if err != nil {
		return models.Incident{}, err
	}
	return cloneIncident(*inc), nil
}

// List returns incidents matching the provided filter, newest first.
func (s *Service) List(ctx context.Context, filter ListFilter) ([]models.Incident, error) {
	items, err := s.store.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	out := make([]models.Incident, len(items))
	for i, item := range items {
		out[i] = cloneIncident(*item)
	}
	return out, nil
}

// Assign updates an incident's assignee and appends an audit entry atomically.
func (s *Service) Assign(ctx context.Context, id, assignee, actor, note string) (models.Incident, error) {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return models.Incident{}, fmt.Errorf("%w: assignee is required", ErrValidation)
	}
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	var updated models.Incident
	err := s.store.WithTx(ctx, func(tx Store) error {
		inc, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		inc.Assignee = assignee
		inc.UpdatedAt = now
		if err := tx.Update(ctx, inc); err != nil {
			return err
		}

		entryNote := fmt.Sprintf("assigned to %s", assignee)
		if note != "" {
			entryNote = fmt.Sprintf("%s: %s", entryNote, note)
		}
		entry, err := s.newAudit(id, "assigned", actor, inc.State, inc.State, entryNote, now)
		if err != nil {
			return err
		}
		if err := tx.AppendAudit(ctx, entry); err != nil {
			return err
		}
		updated = cloneIncident(*inc)
		return nil
	})
	if err != nil {
		return models.Incident{}, err
	}
	return updated, nil
}

// Transition validates and applies a state change with an audit entry atomically.
func (s *Service) Transition(ctx context.Context, id string, to models.IncidentState, actor, note string) (models.Incident, error) {
	if !to.IsValid() {
		return models.Incident{}, fmt.Errorf("%w: invalid target state %q", ErrValidation, to)
	}
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	var updated models.Incident
	err := s.store.WithTx(ctx, func(tx Store) error {
		inc, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		from := inc.State
		if !allowedTransitions[from][to] {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
		}

		// Controlled reopen from resolved or closed requires an explicit note.
		action := string(to)
		if to == models.StateOpen && (from == models.StateResolved || from == models.StateClosed) {
			if note == "" {
				return fmt.Errorf("%w: note is required to reopen an incident", ErrValidation)
			}
			action = "reopened"
			inc.ResolvedAt = nil
		} else if to == models.StateResolved {
			resolvedAt := now
			inc.ResolvedAt = &resolvedAt
		}

		inc.State = to
		inc.UpdatedAt = now
		if err := tx.Update(ctx, inc); err != nil {
			return err
		}
		entry, err := s.newAudit(id, action, actor, from, to, note, now)
		if err != nil {
			return err
		}
		if err := tx.AppendAudit(ctx, entry); err != nil {
			return err
		}
		updated = cloneIncident(*inc)
		return nil
	})
	if err != nil {
		return models.Incident{}, err
	}
	return updated, nil
}

// Audit returns the append-only audit entries for an incident.
func (s *Service) Audit(ctx context.Context, id string) ([]models.AuditEntry, error) {
	entries, err := s.store.ListAudit(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]models.AuditEntry, len(entries))
	for i, e := range entries {
		out[i] = *e
	}
	return out, nil
}

// --- Internal helpers ---

func (s *Service) newAudit(incidentID, action, actor string, from, to models.IncidentState, note string, ts time.Time) (*models.AuditEntry, error) {
	id, err := randomID("aud")
	if err != nil {
		return nil, fmt.Errorf("generate audit id: %w", err)
	}
	return &models.AuditEntry{
		ID:         id,
		IncidentID: incidentID,
		Action:     action,
		Actor:      actor,
		FromState:  from,
		ToState:    to,
		Note:       note,
		Timestamp:  ts,
	}, nil
}

// randomID generates a restart-safe identifier formatted as "<prefix>-<16hex>".
func randomID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "-" + hex.EncodeToString(b[:]), nil
}

func normalizeActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "anonymous"
	}
	return actor
}
