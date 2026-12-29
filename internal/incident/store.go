package incident

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"agenty/internal/models"
)

var (
	// ErrNotFound indicates the requested incident does not exist.
	ErrNotFound = errors.New("incident not found")
	// ErrInvalidTransition indicates a disallowed lifecycle state change.
	ErrInvalidTransition = errors.New("invalid state transition")
	// ErrValidation indicates invalid caller-supplied input.
	ErrValidation = errors.New("invalid input")
)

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

// CreateInput holds validated fields required to create an incident.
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

// ListFilter filters incidents returned by List.
type ListFilter struct {
	State   models.IncidentState
	Service string
}

// Store defines the persistence contract for incidents and append-only audit entries.
type Store interface {
	Create(in CreateInput) (models.Incident, error)
	Get(id string) (models.Incident, error)
	List(filter ListFilter) ([]models.Incident, error)
	Assign(id, assignee, actor, note string) (models.Incident, error)
	Transition(id string, to models.IncidentState, actor, note string) (models.Incident, error)
	Audit(id string) ([]models.AuditEntry, error)
}

// MemoryStore is a thread-safe in-memory Store implementation for Slice 1.
type MemoryStore struct {
	mu        sync.RWMutex
	nextIncID uint64
	nextAudID uint64
	incidents map[string]models.Incident
	audits    map[string][]models.AuditEntry
}

// NewMemoryStore initializes an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		incidents: make(map[string]models.Incident),
		audits:    make(map[string][]models.AuditEntry),
	}
}

// Create stores a new open incident and appends a creation audit entry.
func (s *MemoryStore) Create(in CreateInput) (models.Incident, error) {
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

	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextIncID++
	id := fmt.Sprintf("inc-%d", s.nextIncID)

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

	s.incidents[id] = inc
	s.appendAuditLocked(id, "created", actor, "", models.StateOpen, inc.Title, now)
	return cloneIncident(inc), nil
}

// Get returns a copy of the incident with the given ID.
func (s *MemoryStore) Get(id string) (models.Incident, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	inc, ok := s.incidents[id]
	if !ok {
		return models.Incident{}, ErrNotFound
	}
	return cloneIncident(inc), nil
}

// List returns copies of incidents matching the provided filter, newest first.
func (s *MemoryStore) List(filter ListFilter) ([]models.Incident, error) {
	if filter.State != "" && !filter.State.IsValid() {
		return nil, fmt.Errorf("%w: invalid state %q", ErrValidation, filter.State)
	}
	service := strings.TrimSpace(filter.Service)

	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]models.Incident, 0, len(s.incidents))
	for _, inc := range s.incidents {
		if filter.State != "" && inc.State != filter.State {
			continue
		}
		if service != "" && inc.Service != service {
			continue
		}
		out = append(out, cloneIncident(inc))
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// Assign updates an incident's assignee and appends an assignment audit entry.
func (s *MemoryStore) Assign(id, assignee, actor, note string) (models.Incident, error) {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return models.Incident{}, fmt.Errorf("%w: assignee is required", ErrValidation)
	}
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	inc, ok := s.incidents[id]
	if !ok {
		return models.Incident{}, ErrNotFound
	}

	inc.Assignee = assignee
	inc.UpdatedAt = now
	s.incidents[id] = inc

	entryNote := fmt.Sprintf("assigned to %s", assignee)
	if note != "" {
		entryNote = fmt.Sprintf("%s: %s", entryNote, note)
	}
	s.appendAuditLocked(id, "assigned", actor, inc.State, inc.State, entryNote, now)
	return cloneIncident(inc), nil
}

// Transition validates and applies a state change, appending an audit entry.
func (s *MemoryStore) Transition(id string, to models.IncidentState, actor, note string) (models.Incident, error) {
	if !to.IsValid() {
		return models.Incident{}, fmt.Errorf("%w: invalid target state %q", ErrValidation, to)
	}
	actor = normalizeActor(actor)
	note = strings.TrimSpace(note)
	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	inc, ok := s.incidents[id]
	if !ok {
		return models.Incident{}, ErrNotFound
	}

	from := inc.State
	if !allowedTransitions[from][to] {
		return models.Incident{}, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}

	// Controlled reopen from resolved or closed requires an explicit note.
	action := string(to)
	if to == models.StateOpen && (from == models.StateResolved || from == models.StateClosed) {
		if note == "" {
			return models.Incident{}, fmt.Errorf("%w: note is required to reopen an incident", ErrValidation)
		}
		action = "reopened"
		inc.ResolvedAt = nil
	} else if to == models.StateResolved {
		resolvedAt := now
		inc.ResolvedAt = &resolvedAt
	}

	inc.State = to
	inc.UpdatedAt = now
	s.incidents[id] = inc
	s.appendAuditLocked(id, action, actor, from, to, note, now)
	return cloneIncident(inc), nil
}

// Audit returns a copy of all append-only audit entries for an incident.
func (s *MemoryStore) Audit(id string) ([]models.AuditEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, ok := s.incidents[id]; !ok {
		return nil, ErrNotFound
	}
	entries := s.audits[id]
	out := make([]models.AuditEntry, len(entries))
	copy(out, entries)
	return out, nil
}

func (s *MemoryStore) appendAuditLocked(incidentID, action, actor string, from, to models.IncidentState, note string, ts time.Time) {
	s.nextAudID++
	entry := models.AuditEntry{
		ID:         fmt.Sprintf("aud-%d", s.nextAudID),
		IncidentID: incidentID,
		Action:     action,
		Actor:      actor,
		FromState:  from,
		ToState:    to,
		Note:       note,
		Timestamp:  ts,
	}
	s.audits[incidentID] = append(s.audits[incidentID], entry)
}

func normalizeActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "anonymous"
	}
	return actor
}

func cloneIncident(inc models.Incident) models.Incident {
	if inc.ResolvedAt != nil {
		t := *inc.ResolvedAt
		inc.ResolvedAt = &t
	}
	return inc
}
