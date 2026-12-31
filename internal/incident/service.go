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

// Assign updates an incident's primary assignee participant, syncs Incident.Assignee, and records audit entries atomically.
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
		if err := s.replaceAssigneeTx(ctx, tx, inc, assignee, actor, note, now); err != nil {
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

// AddParticipant attaches a human, AI agent, or service account to an incident and audits the change atomically.
func (s *Service) AddParticipant(ctx context.Context, incidentID, identity string, role models.ParticipantRole, actor, note string) (models.Participant, error) {
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return models.Participant{}, fmt.Errorf("%w: identity is required", ErrValidation)
	}
	if !role.IsValid() {
		return models.Participant{}, fmt.Errorf("%w: invalid role %q", ErrValidation, role)
	}
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	var created models.Participant
	err := s.store.WithTx(ctx, func(tx Store) error {
		inc, err := tx.Get(ctx, incidentID)
		if err != nil {
			return err
		}
		if role == models.RoleAssignee {
			existing, err := tx.ListParticipants(ctx, incidentID)
			if err != nil {
				return err
			}
			for _, p := range existing {
				if p.Role == models.RoleAssignee {
					if p.Identity == identity {
						return ErrAlreadyExists
					}
					if err := s.removeParticipantAndAuditTx(ctx, tx, p, actor, "replaced by "+identity, now); err != nil {
						return err
					}
				}
			}
			inc.Assignee = identity
			inc.UpdatedAt = now
			if err := tx.Update(ctx, inc); err != nil {
				return err
			}
		}

		pid, err := randomID("prt")
		if err != nil {
			return fmt.Errorf("generate participant id: %w", err)
		}
		p := models.Participant{
			ID:         pid,
			IncidentID: incidentID,
			Identity:   identity,
			Role:       role,
			AddedAt:    now,
			AddedBy:    actor,
		}
		if err := tx.AddParticipant(ctx, &p); err != nil {
			return err
		}

		entryNote := fmt.Sprintf("added %s (%s)", identity, role)
		if note != "" {
			entryNote = fmt.Sprintf("%s: %s", entryNote, note)
		}
		entry, err := s.newAudit(incidentID, "participant_added", actor, inc.State, inc.State, entryNote, now)
		if err != nil {
			return err
		}
		if err := tx.AppendAudit(ctx, entry); err != nil {
			return err
		}
		created = p
		return nil
	})
	if err != nil {
		return models.Participant{}, err
	}
	return created, nil
}

// RemoveParticipant detaches a participant from an incident, clearing Incident.Assignee if needed, and audits atomically.
func (s *Service) RemoveParticipant(ctx context.Context, incidentID, participantID, actor, note string) error {
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	return s.store.WithTx(ctx, func(tx Store) error {
		inc, err := tx.Get(ctx, incidentID)
		if err != nil {
			return err
		}
		list, err := tx.ListParticipants(ctx, incidentID)
		if err != nil {
			return err
		}
		var target *models.Participant
		for _, p := range list {
			if p.ID == participantID {
				target = p
				break
			}
		}
		if target == nil {
			return ErrNotFound
		}
		if err := s.removeParticipantAndAuditTx(ctx, tx, target, actor, note, now); err != nil {
			return err
		}
		if target.Role == models.RoleAssignee {
			inc.Assignee = ""
			inc.UpdatedAt = now
			if err := tx.Update(ctx, inc); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListParticipants returns all participants currently attached to an incident.
func (s *Service) ListParticipants(ctx context.Context, incidentID string) ([]models.Participant, error) {
	items, err := s.store.ListParticipants(ctx, incidentID)
	if err != nil {
		return nil, err
	}
	out := make([]models.Participant, len(items))
	for i, p := range items {
		out[i] = *p
	}
	return out, nil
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

func (s *Service) replaceAssigneeTx(ctx context.Context, tx Store, inc *models.Incident, assignee, actor, note string, now time.Time) error {
	existing, err := tx.ListParticipants(ctx, inc.ID)
	if err != nil {
		return err
	}
	alreadyAssigned := false
	for _, p := range existing {
		if p.Role == models.RoleAssignee {
			if p.Identity == assignee {
				alreadyAssigned = true
				continue
			}
			if err := s.removeParticipantAndAuditTx(ctx, tx, p, actor, "replaced by "+assignee, now); err != nil {
				return err
			}
		}
	}
	if !alreadyAssigned {
		pid, err := randomID("prt")
		if err != nil {
			return fmt.Errorf("generate participant id: %w", err)
		}
		if err := tx.AddParticipant(ctx, &models.Participant{
			ID:         pid,
			IncidentID: inc.ID,
			Identity:   assignee,
			Role:       models.RoleAssignee,
			AddedAt:    now,
			AddedBy:    actor,
		}); err != nil {
			return err
		}
	}
	inc.Assignee = assignee
	inc.UpdatedAt = now
	return tx.Update(ctx, inc)
}

func (s *Service) removeParticipantAndAuditTx(ctx context.Context, tx Store, p *models.Participant, actor, note string, now time.Time) error {
	if err := tx.RemoveParticipant(ctx, p.IncidentID, p.ID); err != nil {
		return err
	}
	inc, err := tx.Get(ctx, p.IncidentID)
	if err != nil {
		return err
	}
	entryNote := fmt.Sprintf("removed %s (%s)", p.Identity, p.Role)
	if note != "" {
		entryNote = fmt.Sprintf("%s: %s", entryNote, note)
	}
	entry, err := s.newAudit(p.IncidentID, "participant_removed", actor, inc.State, inc.State, entryNote, now)
	if err != nil {
		return err
	}
	return tx.AppendAudit(ctx, entry)
}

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
