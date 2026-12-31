/**
 * @file internal/models/incidents.go
 * @brief Shared data transfer objects and domain types for incidents and triage.
 * @details Holds pure structs and constants with no dependencies on HTTP or storage:
 *          - IncidentPayload / TriageResult: used by POST /api/v1/incidents/triage.
 *          - IncidentState / Incident / AuditEntry: used by internal/incident and internal/api.
 *          - ParticipantRole / Participant: multi-role tracking (humans, AI agents, service accounts).
 */
package models

import "time"

// IncidentPayload matches the incoming JSON payload for triage requests.
type IncidentPayload struct {
	Service string `json:"service"`
	Logs    string `json:"logs"`
	Env     string `json:"environment"`
}

// TriageResult matches the JSON response returned after classification.
type TriageResult struct {
	Severity            string  `json:"severity"`
	CauseCategory       string  `json:"causeCategory"`
	ActionRec           string  `json:"actionRec"`
	InterferenceLatency float64 `json:"interferenceLatency"`
}

// IncidentState represents a valid lifecycle state of an incident.
type IncidentState string

const (
	StateOpen          IncidentState = "open"
	StateAcknowledged  IncidentState = "acknowledged"
	StateInvestigating IncidentState = "investigating"
	StateResolved      IncidentState = "resolved"
	StateClosed        IncidentState = "closed"
)

// IsValid reports whether s is a recognized incident lifecycle state.
func (s IncidentState) IsValid() bool {
	switch s {
	case StateOpen, StateAcknowledged, StateInvestigating, StateResolved, StateClosed:
		return true
	default:
		return false
	}
}

// Incident represents a tracked operational incident and its current state.
type Incident struct {
	ID            string        `json:"id"`
	Title         string        `json:"title"`
	Description   string        `json:"description"`
	Service       string        `json:"service"`
	Env           string        `json:"environment"`
	Severity      string        `json:"severity"`
	CauseCategory string        `json:"causeCategory"`
	ActionRec     string        `json:"actionRec"`
	State         IncidentState `json:"state"`
	Assignee      string        `json:"assignee,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
	ResolvedAt    *time.Time    `json:"resolvedAt,omitempty"`
}

// AuditEntry is an immutable append-only record of an incident action.
type AuditEntry struct {
	ID         string        `json:"id"`
	IncidentID string        `json:"incidentId"`
	Action     string        `json:"action"`
	Actor      string        `json:"actor"`
	FromState  IncidentState `json:"fromState,omitempty"`
	ToState    IncidentState `json:"toState,omitempty"`
	Note       string        `json:"note,omitempty"`
	Timestamp  time.Time     `json:"timestamp"`
}

// ParticipantRole identifies a participant's role on an incident.
type ParticipantRole string

const (
	RoleAssignee     ParticipantRole = "assignee"
	RoleCoProgrammer ParticipantRole = "co-programmer"
	RoleEvaluator    ParticipantRole = "evaluator"
	RoleMaintainer   ParticipantRole = "maintainer"
	RoleReporter     ParticipantRole = "reporter"
)

// IsValid reports whether r is a recognized participant role.
func (r ParticipantRole) IsValid() bool {
	switch r {
	case RoleAssignee, RoleCoProgrammer, RoleEvaluator, RoleMaintainer, RoleReporter:
		return true
	default:
		return false
	}
}

// Participant records a human, AI agent, or service account attached to an incident.
type Participant struct {
	ID         string          `json:"id"`
	IncidentID string          `json:"incidentId"`
	Identity   string          `json:"identity"`
	Role       ParticipantRole `json:"role"`
	AddedAt    time.Time       `json:"addedAt"`
	AddedBy    string          `json:"addedBy"`
}
