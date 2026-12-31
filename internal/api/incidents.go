/**
 * @file internal/api/incidents.go
 * @brief HTTP handlers for Slice 1 incident lifecycle endpoints (unauthenticated for now).
 * @details File layout:
 *          1. IncidentHandler struct, constructor, and request payload DTOs.
 *          2. CRUD handlers (Create, List, Get).
 *          3. Lifecycle action handlers (Assign, Transition factory, Audit).
 *          4. Error mapping from internal/incident sentinel errors to HTTP status codes.
 *          Wiring: router.go -> IncidentHandler -> incident.Service (plus TriageHandler for metrics).
 */
package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"agenty/internal/incident"
	"agenty/internal/models"
)

// --- 1. Handler and request DTOs ---

// IncidentHandler exposes unauthenticated Slice 1 incident lifecycle endpoints.
type IncidentHandler struct {
	service *incident.Service
	triage  *TriageHandler
}

// NewIncidentHandler wires an incident Service and triage metrics handler.
func NewIncidentHandler(service *incident.Service, triage *TriageHandler) *IncidentHandler {
	return &IncidentHandler{service: service, triage: triage}
}

type createIncidentRequest struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Service     string `json:"service"`
	Logs        string `json:"logs"`
	Env         string `json:"environment"`
	Actor       string `json:"actor"`
}

type assignRequest struct {
	Assignee string `json:"assignee"`
	Actor    string `json:"actor"`
	Note     string `json:"note"`
}

type transitionRequest struct {
	Actor string `json:"actor"`
	Note  string `json:"note"`
}

type addParticipantRequest struct {
	Identity string                 `json:"identity"`
	Role     models.ParticipantRole `json:"role"`
	Actor    string                 `json:"actor"`
	Note     string                 `json:"note"`
}

// --- 2. CRUD handlers ---

// Create handles POST /api/v1/incidents (unauthenticated for Slice 1).
func (h *IncidentHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req createIncidentRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var severity, category, action string
	if strings.TrimSpace(req.Logs) != "" {
		start := time.Now()
		severity, category, action = classifyLogs(req.Logs)
		service := strings.TrimSpace(req.Service)
		if service == "" {
			service = "unknown"
		}
		h.triage.recordMetrics(service, severity, time.Since(start))
	}

	inc, err := h.service.Create(r.Context(), incident.CreateInput{
		Title:         req.Title,
		Description:   req.Description,
		Service:       req.Service,
		Env:           req.Env,
		Severity:      severity,
		CauseCategory: category,
		ActionRec:     action,
		Actor:         req.Actor,
	})
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, inc)
}

// List handles GET /api/v1/incidents with optional state and service filters.
func (h *IncidentHandler) List(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := incident.ListFilter{
		State:   models.IncidentState(strings.TrimSpace(q.Get("state"))),
		Service: q.Get("service"),
	}
	items, err := h.service.List(r.Context(), filter)
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// Get handles GET /api/v1/incidents/{id}.
func (h *IncidentHandler) Get(w http.ResponseWriter, r *http.Request) {
	inc, err := h.service.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

// --- 3. Lifecycle and audit handlers ---

// Assign handles POST /api/v1/incidents/{id}/assign (unauthenticated for Slice 1).
func (h *IncidentHandler) Assign(w http.ResponseWriter, r *http.Request) {
	var req assignRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	inc, err := h.service.Assign(r.Context(), r.PathValue("id"), req.Assignee, req.Actor, req.Note)
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

// Transition returns a handler that transitions an incident to the target state.
func (h *IncidentHandler) Transition(target models.IncidentState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req transitionRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		inc, err := h.service.Transition(r.Context(), r.PathValue("id"), target, req.Actor, req.Note)
		if err != nil {
			writeIncidentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, inc)
	}
}

// Audit handles GET /api/v1/incidents/{id}/audit.
func (h *IncidentHandler) Audit(w http.ResponseWriter, r *http.Request) {
	entries, err := h.service.Audit(r.Context(), r.PathValue("id"))
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// AddParticipant handles POST /api/v1/incidents/{id}/participants (unauthenticated for Slice 1).
func (h *IncidentHandler) AddParticipant(w http.ResponseWriter, r *http.Request) {
	var req addParticipantRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := h.service.AddParticipant(r.Context(), r.PathValue("id"), req.Identity, req.Role, req.Actor, req.Note)
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

// ListParticipants handles GET /api/v1/incidents/{id}/participants.
func (h *IncidentHandler) ListParticipants(w http.ResponseWriter, r *http.Request) {
	items, err := h.service.ListParticipants(r.Context(), r.PathValue("id"))
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// RemoveParticipant handles DELETE /api/v1/incidents/{id}/participants/{participantID} (unauthenticated for Slice 1).
func (h *IncidentHandler) RemoveParticipant(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	err := h.service.RemoveParticipant(r.Context(), r.PathValue("id"), r.PathValue("participantID"), q.Get("actor"), q.Get("note"))
	if err != nil {
		writeIncidentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- 4. Domain-to-HTTP error mapping ---

func writeIncidentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, incident.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, incident.ErrInvalidTransition), errors.Is(err, incident.ErrAlreadyExists):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, incident.ErrValidation):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
