/**
 * @file internal/incident/sqlite_store.go
 * @brief SQLite-backed Store implementation using pure-Go modernc.org/sqlite.
 * @details File layout:
 *          1. Schema DDL and SQL query interface (sqlQuerier shared by *sql.DB and *sql.Tx).
 *          2. SQLiteStore struct, constructor (pragmas + schema init), and Close.
 *          3. Store interface methods delegating to shared helpers.
 *          4. sqliteTx: transaction-bound Store view active during WithTx.
 *          5. Shared parameterized SQL helpers and error/timestamp conversion.
 *          Wiring: incident.NewStore("sqlite", path) -> SQLiteStore -> incident.NewService(store).
 */
package incident

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"agenty/internal/models"

	_ "modernc.org/sqlite"
)

// --- 1. Schema and shared query interface ---

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS incidents (
    id             TEXT PRIMARY KEY,
    title          TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    service        TEXT NOT NULL,
    environment    TEXT NOT NULL DEFAULT '',
    severity       TEXT NOT NULL DEFAULT '',
    cause_category TEXT NOT NULL DEFAULT '',
    action_rec     TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL,
    assignee       TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    resolved_at    TEXT
);

CREATE INDEX IF NOT EXISTS idx_incidents_state_service
    ON incidents (state, service);

CREATE TABLE IF NOT EXISTS audit_entries (
    id          TEXT PRIMARY KEY,
    incident_id TEXT NOT NULL REFERENCES incidents(id) ON DELETE RESTRICT,
    action      TEXT NOT NULL,
    actor       TEXT NOT NULL,
    from_state  TEXT NOT NULL DEFAULT '',
    to_state    TEXT NOT NULL DEFAULT '',
    note        TEXT NOT NULL DEFAULT '',
    timestamp   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_entries_incident_id
    ON audit_entries (incident_id);

CREATE TABLE IF NOT EXISTS participants (
    id          TEXT PRIMARY KEY,
    incident_id TEXT NOT NULL REFERENCES incidents(id) ON DELETE RESTRICT,
    identity    TEXT NOT NULL,
    role        TEXT NOT NULL,
    added_at    TEXT NOT NULL,
    added_by    TEXT NOT NULL,
    UNIQUE (incident_id, identity, role)
);

CREATE INDEX IF NOT EXISTS idx_participants_incident_id
    ON participants (incident_id);
`

type sqlQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// --- 2. SQLiteStore constructor and lifecycle ---

// SQLiteStore is a persistent Store backed by a single SQLite database file.
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore opens (or creates) the SQLite database at path, applies pragmas, and initializes the schema.
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "agenty.db"
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	// Single connection avoids write-lock contention on SQLite.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}

	if _, err := db.Exec(sqliteSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}

	return &SQLiteStore{db: db}, nil
}

// Close closes the underlying SQLite database handle.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

// --- 3. Store interface methods ---

func (s *SQLiteStore) Create(ctx context.Context, inc *models.Incident) error {
	return createIncidentSQL(ctx, s.db, inc)
}

func (s *SQLiteStore) Get(ctx context.Context, id string) (*models.Incident, error) {
	return getIncidentSQL(ctx, s.db, id)
}

func (s *SQLiteStore) List(ctx context.Context, filter ListFilter) ([]*models.Incident, error) {
	return listIncidentsSQL(ctx, s.db, filter)
}

func (s *SQLiteStore) Update(ctx context.Context, inc *models.Incident) error {
	return updateIncidentSQL(ctx, s.db, inc)
}

func (s *SQLiteStore) AppendAudit(ctx context.Context, entry *models.AuditEntry) error {
	return appendAuditSQL(ctx, s.db, entry)
}

func (s *SQLiteStore) ListAudit(ctx context.Context, incidentID string) ([]*models.AuditEntry, error) {
	return listAuditSQL(ctx, s.db, incidentID)
}

func (s *SQLiteStore) AddParticipant(ctx context.Context, p *models.Participant) error {
	return addParticipantSQL(ctx, s.db, p)
}

func (s *SQLiteStore) RemoveParticipant(ctx context.Context, incidentID, participantID string) error {
	return removeParticipantSQL(ctx, s.db, incidentID, participantID)
}

func (s *SQLiteStore) ListParticipants(ctx context.Context, incidentID string) ([]*models.Participant, error) {
	return listParticipantsSQL(ctx, s.db, incidentID)
}

// WithTx executes fn inside a SQL transaction, rolling back on error or panic.
func (s *SQLiteStore) WithTx(ctx context.Context, fn func(tx Store) error) (err error) {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sqlite tx: %w", err)
	}

	committed := false
	defer func() {
		if r := recover(); r != nil {
			_ = sqlTx.Rollback()
			panic(r)
		}
		if !committed {
			_ = sqlTx.Rollback()
		}
	}()

	if err := fn(&sqliteTx{tx: sqlTx}); err != nil {
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit sqlite tx: %w", err)
	}
	committed = true
	return nil
}

// --- 4. Transaction-bound Store view ---

type sqliteTx struct {
	tx *sql.Tx
}

func (t *sqliteTx) Create(ctx context.Context, inc *models.Incident) error {
	return createIncidentSQL(ctx, t.tx, inc)
}

func (t *sqliteTx) Get(ctx context.Context, id string) (*models.Incident, error) {
	return getIncidentSQL(ctx, t.tx, id)
}

func (t *sqliteTx) List(ctx context.Context, filter ListFilter) ([]*models.Incident, error) {
	return listIncidentsSQL(ctx, t.tx, filter)
}

func (t *sqliteTx) Update(ctx context.Context, inc *models.Incident) error {
	return updateIncidentSQL(ctx, t.tx, inc)
}

func (t *sqliteTx) AppendAudit(ctx context.Context, entry *models.AuditEntry) error {
	return appendAuditSQL(ctx, t.tx, entry)
}

func (t *sqliteTx) ListAudit(ctx context.Context, incidentID string) ([]*models.AuditEntry, error) {
	return listAuditSQL(ctx, t.tx, incidentID)
}

func (t *sqliteTx) AddParticipant(ctx context.Context, p *models.Participant) error {
	return addParticipantSQL(ctx, t.tx, p)
}

func (t *sqliteTx) RemoveParticipant(ctx context.Context, incidentID, participantID string) error {
	return removeParticipantSQL(ctx, t.tx, incidentID, participantID)
}

func (t *sqliteTx) ListParticipants(ctx context.Context, incidentID string) ([]*models.Participant, error) {
	return listParticipantsSQL(ctx, t.tx, incidentID)
}

// WithTx executes fn directly within the already-open SQL transaction.
func (t *sqliteTx) WithTx(ctx context.Context, fn func(tx Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(t)
}

// --- 5. Shared parameterized SQL helpers ---

func createIncidentSQL(ctx context.Context, q sqlQuerier, inc *models.Incident) error {
	if inc == nil || inc.ID == "" {
		return fmt.Errorf("%w: incident id is required", ErrValidation)
	}

	var resolvedAt sql.NullString
	if inc.ResolvedAt != nil {
		resolvedAt = sql.NullString{String: formatTime(*inc.ResolvedAt), Valid: true}
	}

	_, err := q.ExecContext(ctx, `
		INSERT INTO incidents (
			id, title, description, service, environment,
			severity, cause_category, action_rec, state, assignee,
			created_at, updated_at, resolved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inc.ID, inc.Title, inc.Description, inc.Service, inc.Env,
		inc.Severity, inc.CauseCategory, inc.ActionRec, string(inc.State), inc.Assignee,
		formatTime(inc.CreatedAt), formatTime(inc.UpdatedAt), resolvedAt,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("insert incident: %w", err)
	}
	return nil
}

func getIncidentSQL(ctx context.Context, q sqlQuerier, id string) (*models.Incident, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, title, description, service, environment,
		       severity, cause_category, action_rec, state, assignee,
		       created_at, updated_at, resolved_at
		FROM incidents
		WHERE id = ?`, id)

	inc, err := scanIncident(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get incident: %w", err)
	}
	return inc, nil
}

func listIncidentsSQL(ctx context.Context, q sqlQuerier, filter ListFilter) ([]*models.Incident, error) {
	if filter.State != "" && !filter.State.IsValid() {
		return nil, fmt.Errorf("%w: invalid state %q", ErrValidation, filter.State)
	}

	var clauses []string
	var args []any
	if filter.State != "" {
		clauses = append(clauses, "state = ?")
		args = append(args, string(filter.State))
	}
	if service := strings.TrimSpace(filter.Service); service != "" {
		clauses = append(clauses, "service = ?")
		args = append(args, service)
	}

	query := `
		SELECT id, title, description, service, environment,
		       severity, cause_category, action_rec, state, assignee,
		       created_at, updated_at, resolved_at
		FROM incidents`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC"

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list incidents: %w", err)
	}
	defer rows.Close()

	out := make([]*models.Incident, 0)
	for rows.Next() {
		inc, err := scanIncident(rows)
		if err != nil {
			return nil, fmt.Errorf("scan incident: %w", err)
		}
		out = append(out, inc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate incidents: %w", err)
	}
	return out, nil
}

func updateIncidentSQL(ctx context.Context, q sqlQuerier, inc *models.Incident) error {
	if inc == nil || inc.ID == "" {
		return fmt.Errorf("%w: incident id is required", ErrValidation)
	}

	var resolvedAt sql.NullString
	if inc.ResolvedAt != nil {
		resolvedAt = sql.NullString{String: formatTime(*inc.ResolvedAt), Valid: true}
	}

	res, err := q.ExecContext(ctx, `
		UPDATE incidents
		SET title = ?, description = ?, service = ?, environment = ?,
		    severity = ?, cause_category = ?, action_rec = ?, state = ?,
		    assignee = ?, created_at = ?, updated_at = ?, resolved_at = ?
		WHERE id = ?`,
		inc.Title, inc.Description, inc.Service, inc.Env,
		inc.Severity, inc.CauseCategory, inc.ActionRec, string(inc.State),
		inc.Assignee, formatTime(inc.CreatedAt), formatTime(inc.UpdatedAt), resolvedAt,
		inc.ID,
	)
	if err != nil {
		return fmt.Errorf("update incident: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func appendAuditSQL(ctx context.Context, q sqlQuerier, entry *models.AuditEntry) error {
	if entry == nil || entry.IncidentID == "" {
		return fmt.Errorf("%w: audit incident id is required", ErrValidation)
	}

	// Ensure incident exists so missing incidents consistently return ErrNotFound.
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT 1 FROM incidents WHERE id = ?`, entry.IncidentID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("check incident for audit: %w", err)
	}

	_, err := q.ExecContext(ctx, `
		INSERT INTO audit_entries (
			id, incident_id, action, actor, from_state, to_state, note, timestamp
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.IncidentID, entry.Action, entry.Actor,
		string(entry.FromState), string(entry.ToState), entry.Note,
		formatTime(entry.Timestamp),
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}

func listAuditSQL(ctx context.Context, q sqlQuerier, incidentID string) ([]*models.AuditEntry, error) {
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT 1 FROM incidents WHERE id = ?`, incidentID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("check incident for audit list: %w", err)
	}

	rows, err := q.QueryContext(ctx, `
		SELECT id, incident_id, action, actor, from_state, to_state, note, timestamp
		FROM audit_entries
		WHERE incident_id = ?
		ORDER BY rowid ASC`, incidentID)
	if err != nil {
		return nil, fmt.Errorf("list audit entries: %w", err)
	}
	defer rows.Close()

	out := make([]*models.AuditEntry, 0)
	for rows.Next() {
		var e models.AuditEntry
		var fromState, toState, ts string
		if err := rows.Scan(&e.ID, &e.IncidentID, &e.Action, &e.Actor, &fromState, &toState, &e.Note, &ts); err != nil {
			return nil, fmt.Errorf("scan audit entry: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return nil, fmt.Errorf("parse audit timestamp: %w", err)
		}
		e.FromState = models.IncidentState(fromState)
		e.ToState = models.IncidentState(toState)
		e.Timestamp = t
		out = append(out, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit entries: %w", err)
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanIncident(row rowScanner) (*models.Incident, error) {
	var inc models.Incident
	var state, createdAt, updatedAt string
	var resolvedAt sql.NullString

	err := row.Scan(
		&inc.ID, &inc.Title, &inc.Description, &inc.Service, &inc.Env,
		&inc.Severity, &inc.CauseCategory, &inc.ActionRec, &state, &inc.Assignee,
		&createdAt, &updatedAt, &resolvedAt,
	)
	if err != nil {
		return nil, err
	}

	ct, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, fmt.Errorf("parse created_at: %w", err)
	}
	ut, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("parse updated_at: %w", err)
	}
	inc.State = models.IncidentState(state)
	inc.CreatedAt = ct
	inc.UpdatedAt = ut
	if resolvedAt.Valid && resolvedAt.String != "" {
		rt, err := time.Parse(time.RFC3339Nano, resolvedAt.String)
		if err != nil {
			return nil, fmt.Errorf("parse resolved_at: %w", err)
		}
		inc.ResolvedAt = &rt
	}
	return &inc, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint failed")
}

func addParticipantSQL(ctx context.Context, q sqlQuerier, p *models.Participant) error {
	if p == nil || p.ID == "" || p.IncidentID == "" {
		return fmt.Errorf("%w: participant id and incident id are required", ErrValidation)
	}

	var exists int
	if err := q.QueryRowContext(ctx, `SELECT 1 FROM incidents WHERE id = ?`, p.IncidentID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("check incident for participant: %w", err)
	}

	_, err := q.ExecContext(ctx, `
		INSERT INTO participants (id, incident_id, identity, role, added_at, added_by)
		VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.IncidentID, p.Identity, string(p.Role), formatTime(p.AddedAt), p.AddedBy,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("insert participant: %w", err)
	}
	return nil
}

func removeParticipantSQL(ctx context.Context, q sqlQuerier, incidentID, participantID string) error {
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT 1 FROM incidents WHERE id = ?`, incidentID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("check incident for participant removal: %w", err)
	}

	res, err := q.ExecContext(ctx, `
		DELETE FROM participants WHERE incident_id = ? AND id = ?`,
		incidentID, participantID,
	)
	if err != nil {
		return fmt.Errorf("delete participant: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete participant rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func listParticipantsSQL(ctx context.Context, q sqlQuerier, incidentID string) ([]*models.Participant, error) {
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT 1 FROM incidents WHERE id = ?`, incidentID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("check incident for participant list: %w", err)
	}

	rows, err := q.QueryContext(ctx, `
		SELECT id, incident_id, identity, role, added_at, added_by
		FROM participants
		WHERE incident_id = ?
		ORDER BY rowid ASC`, incidentID)
	if err != nil {
		return nil, fmt.Errorf("list participants: %w", err)
	}
	defer rows.Close()

	out := make([]*models.Participant, 0)
	for rows.Next() {
		var p models.Participant
		var role, addedAt string
		if err := rows.Scan(&p.ID, &p.IncidentID, &p.Identity, &role, &addedAt, &p.AddedBy); err != nil {
			return nil, fmt.Errorf("scan participant: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, addedAt)
		if err != nil {
			return nil, fmt.Errorf("parse participant added_at: %w", err)
		}
		p.Role = models.ParticipantRole(role)
		p.AddedAt = t
		out = append(out, &p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate participants: %w", err)
	}
	return out, nil
}
