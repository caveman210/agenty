/**
 * @file internal/incident/store.go
 * @brief Storage contract (CRUD + WithTx) and thread-safe in-memory implementation.
 * @details File layout:
 *          1. Sentinel errors (ErrNotFound, ErrInvalidTransition, ErrValidation, ErrAlreadyExists).
 *          2. ListFilter & Store interface (consumed by incident.Service and future DB adapters).
 *          3. MemoryStore: standalone thread-safe operations + snapshot-based WithTx.
 *          4. memoryTx: staged transaction view active while MemoryStore.WithTx holds the lock.
 *          5. Shared map helpers (*InMaps / *FromMaps) and deep-copy helpers (clone*).
 *          Wiring: incident.NewStore -> MemoryStore -> incident.NewService(store).
 */
package incident

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"agenty/internal/models"
)

// --- 1. Sentinel errors ---

var (
	// ErrNotFound indicates the requested incident does not exist.
	ErrNotFound = errors.New("incident not found")
	// ErrInvalidTransition indicates a disallowed lifecycle state change.
	ErrInvalidTransition = errors.New("invalid state transition")
	// ErrValidation indicates invalid caller-supplied input.
	ErrValidation = errors.New("invalid input")
	// ErrAlreadyExists indicates an incident with the same ID already exists.
	ErrAlreadyExists = errors.New("incident already exists")
)

// --- 2. Storage contract ---

// ListFilter filters incidents returned by List.
type ListFilter struct {
	State   models.IncidentState
	Service string
}

// Store defines the CRUD persistence contract for incidents and append-only audit entries.
type Store interface {
	Create(ctx context.Context, inc *models.Incident) error
	Get(ctx context.Context, id string) (*models.Incident, error)
	List(ctx context.Context, filter ListFilter) ([]*models.Incident, error)
	Update(ctx context.Context, inc *models.Incident) error

	AppendAudit(ctx context.Context, entry *models.AuditEntry) error
	ListAudit(ctx context.Context, incidentID string) ([]*models.AuditEntry, error)

	AddParticipant(ctx context.Context, p *models.Participant) error
	RemoveParticipant(ctx context.Context, incidentID, participantID string) error
	ListParticipants(ctx context.Context, incidentID string) ([]*models.Participant, error)

	// WithTx runs fn atomically; rolls back all changes if fn returns an error.
	WithTx(ctx context.Context, fn func(tx Store) error) error
}

// --- 3. In-memory Store implementation ---

// MemoryStore is a thread-safe in-memory Store with rollback-capable transactions.
type MemoryStore struct {
	mu           sync.RWMutex
	incidents    map[string]models.Incident
	audits       map[string][]models.AuditEntry
	participants map[string][]models.Participant
}

// NewMemoryStore initializes an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		incidents:    make(map[string]models.Incident),
		audits:       make(map[string][]models.AuditEntry),
		participants: make(map[string][]models.Participant),
	}
}

func (s *MemoryStore) Create(ctx context.Context, inc *models.Incident) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return createInMaps(s.incidents, inc)
}

func (s *MemoryStore) Get(ctx context.Context, id string) (*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getFromMaps(s.incidents, id)
}

func (s *MemoryStore) List(ctx context.Context, filter ListFilter) ([]*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return listFromMaps(s.incidents, filter)
}

func (s *MemoryStore) Update(ctx context.Context, inc *models.Incident) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return updateInMaps(s.incidents, inc)
}

func (s *MemoryStore) AppendAudit(ctx context.Context, entry *models.AuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return appendAuditInMaps(s.incidents, s.audits, entry)
}

func (s *MemoryStore) ListAudit(ctx context.Context, incidentID string) ([]*models.AuditEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return listAuditFromMaps(s.incidents, s.audits, incidentID)
}

func (s *MemoryStore) AddParticipant(ctx context.Context, p *models.Participant) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return addParticipantInMaps(s.incidents, s.participants, p)
}

func (s *MemoryStore) RemoveParticipant(ctx context.Context, incidentID, participantID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return removeParticipantInMaps(s.incidents, s.participants, incidentID, participantID)
}

func (s *MemoryStore) ListParticipants(ctx context.Context, incidentID string) ([]*models.Participant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return listParticipantsFromMaps(s.incidents, s.participants, incidentID)
}

// WithTx executes fn against a staged snapshot under a write lock, committing only on nil error.
func (s *MemoryStore) WithTx(ctx context.Context, fn func(tx Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx := &memoryTx{
		incidents:    cloneIncidentMap(s.incidents),
		audits:       cloneAuditMap(s.audits),
		participants: cloneParticipantMap(s.participants),
	}
	if err := fn(tx); err != nil {
		return err
	}
	s.incidents = tx.incidents
	s.audits = tx.audits
	s.participants = tx.participants
	return nil
}

// --- 4. Staged transaction view ---

// memoryTx operates on staged maps while MemoryStore.WithTx holds the write lock.
type memoryTx struct {
	incidents    map[string]models.Incident
	audits       map[string][]models.AuditEntry
	participants map[string][]models.Participant
}

func (t *memoryTx) Create(ctx context.Context, inc *models.Incident) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return createInMaps(t.incidents, inc)
}

func (t *memoryTx) Get(ctx context.Context, id string) (*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return getFromMaps(t.incidents, id)
}

func (t *memoryTx) List(ctx context.Context, filter ListFilter) ([]*models.Incident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return listFromMaps(t.incidents, filter)
}

func (t *memoryTx) Update(ctx context.Context, inc *models.Incident) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return updateInMaps(t.incidents, inc)
}

func (t *memoryTx) AppendAudit(ctx context.Context, entry *models.AuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return appendAuditInMaps(t.incidents, t.audits, entry)
}

func (t *memoryTx) ListAudit(ctx context.Context, incidentID string) ([]*models.AuditEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return listAuditFromMaps(t.incidents, t.audits, incidentID)
}

func (t *memoryTx) AddParticipant(ctx context.Context, p *models.Participant) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return addParticipantInMaps(t.incidents, t.participants, p)
}

func (t *memoryTx) RemoveParticipant(ctx context.Context, incidentID, participantID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return removeParticipantInMaps(t.incidents, t.participants, incidentID, participantID)
}

func (t *memoryTx) ListParticipants(ctx context.Context, incidentID string) ([]*models.Participant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return listParticipantsFromMaps(t.incidents, t.participants, incidentID)
}

// WithTx executes fn directly within the already-open transaction.
func (t *memoryTx) WithTx(ctx context.Context, fn func(tx Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(t)
}

// --- 5. Shared map and clone helpers ---

func createInMaps(incidents map[string]models.Incident, inc *models.Incident) error {
	if inc == nil || inc.ID == "" {
		return fmt.Errorf("%w: incident id is required", ErrValidation)
	}
	if _, exists := incidents[inc.ID]; exists {
		return ErrAlreadyExists
	}
	incidents[inc.ID] = cloneIncident(*inc)
	return nil
}

func getFromMaps(incidents map[string]models.Incident, id string) (*models.Incident, error) {
	inc, ok := incidents[id]
	if !ok {
		return nil, ErrNotFound
	}
	c := cloneIncident(inc)
	return &c, nil
}

func listFromMaps(incidents map[string]models.Incident, filter ListFilter) ([]*models.Incident, error) {
	if filter.State != "" && !filter.State.IsValid() {
		return nil, fmt.Errorf("%w: invalid state %q", ErrValidation, filter.State)
	}
	service := strings.TrimSpace(filter.Service)

	out := make([]*models.Incident, 0, len(incidents))
	for _, inc := range incidents {
		if filter.State != "" && inc.State != filter.State {
			continue
		}
		if service != "" && inc.Service != service {
			continue
		}
		c := cloneIncident(inc)
		out = append(out, &c)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func updateInMaps(incidents map[string]models.Incident, inc *models.Incident) error {
	if inc == nil || inc.ID == "" {
		return fmt.Errorf("%w: incident id is required", ErrValidation)
	}
	if _, ok := incidents[inc.ID]; !ok {
		return ErrNotFound
	}
	incidents[inc.ID] = cloneIncident(*inc)
	return nil
}

func appendAuditInMaps(incidents map[string]models.Incident, audits map[string][]models.AuditEntry, entry *models.AuditEntry) error {
	if entry == nil || entry.IncidentID == "" {
		return fmt.Errorf("%w: audit incident id is required", ErrValidation)
	}
	if _, ok := incidents[entry.IncidentID]; !ok {
		return ErrNotFound
	}
	audits[entry.IncidentID] = append(audits[entry.IncidentID], *entry)
	return nil
}

func listAuditFromMaps(incidents map[string]models.Incident, audits map[string][]models.AuditEntry, incidentID string) ([]*models.AuditEntry, error) {
	if _, ok := incidents[incidentID]; !ok {
		return nil, ErrNotFound
	}
	entries := audits[incidentID]
	out := make([]*models.AuditEntry, len(entries))
	for i, e := range entries {
		c := e
		out[i] = &c
	}
	return out, nil
}

func cloneIncident(inc models.Incident) models.Incident {
	if inc.ResolvedAt != nil {
		t := *inc.ResolvedAt
		inc.ResolvedAt = &t
	}
	return inc
}

func cloneIncidentMap(src map[string]models.Incident) map[string]models.Incident {
	dst := make(map[string]models.Incident, len(src))
	for k, v := range src {
		dst[k] = cloneIncident(v)
	}
	return dst
}

func cloneAuditMap(src map[string][]models.AuditEntry) map[string][]models.AuditEntry {
	dst := make(map[string][]models.AuditEntry, len(src))
	for k, v := range src {
		copied := make([]models.AuditEntry, len(v))
		copy(copied, v)
		dst[k] = copied
	}
	return dst
}

func addParticipantInMaps(incidents map[string]models.Incident, participants map[string][]models.Participant, p *models.Participant) error {
	if p == nil || p.ID == "" || p.IncidentID == "" {
		return fmt.Errorf("%w: participant id and incident id are required", ErrValidation)
	}
	if _, ok := incidents[p.IncidentID]; !ok {
		return ErrNotFound
	}
	for _, existing := range participants[p.IncidentID] {
		if existing.ID == p.ID || (existing.Identity == p.Identity && existing.Role == p.Role) {
			return ErrAlreadyExists
		}
	}
	participants[p.IncidentID] = append(participants[p.IncidentID], *p)
	return nil
}

func removeParticipantInMaps(incidents map[string]models.Incident, participants map[string][]models.Participant, incidentID, participantID string) error {
	if _, ok := incidents[incidentID]; !ok {
		return ErrNotFound
	}
	list := participants[incidentID]
	for i, existing := range list {
		if existing.ID == participantID {
			participants[incidentID] = append(list[:i], list[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

func listParticipantsFromMaps(incidents map[string]models.Incident, participants map[string][]models.Participant, incidentID string) ([]*models.Participant, error) {
	if _, ok := incidents[incidentID]; !ok {
		return nil, ErrNotFound
	}
	list := participants[incidentID]
	out := make([]*models.Participant, len(list))
	for i, p := range list {
		c := p
		out[i] = &c
	}
	return out, nil
}

func cloneParticipantMap(src map[string][]models.Participant) map[string][]models.Participant {
	dst := make(map[string][]models.Participant, len(src))
	for k, v := range src {
		copied := make([]models.Participant, len(v))
		copy(copied, v)
		dst[k] = copied
	}
	return dst
}
