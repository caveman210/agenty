/**
 * @file internal/api/incidents_test.go
 * @brief End-to-end HTTP tests for the Slice 1 incident lifecycle, audit trail, filters, and error codes.
 */
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenty/internal/incident"
	"agenty/internal/models"
)

func doJSON(t *testing.T, router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestIncidentLifecycleAPI(t *testing.T) {
	router := NewRouter(incident.NewMemoryStore())

	// Create incident with logs so classification runs automatically.
	rec := doJSON(t, router, http.MethodPost, "/api/v1/incidents",
		`{"title":"OOM on worker","description":"container killed","service":"worker","logs":"OOM killer invoked","environment":"prod","actor":"alice"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var inc models.Incident
	if err := json.NewDecoder(rec.Body).Decode(&inc); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if inc.Severity != "SEV-1" || inc.CauseCategory != "INFRASTRUCTURE_FAILURE" || inc.State != models.StateOpen {
		t.Fatalf("unexpected created incident: %+v", inc)
	}

	// Illegal transition: open -> close should return 409.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/close", `{"actor":"alice"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("illegal close expected 409, got %d", rec.Code)
	}

	// Legal lifecycle: assign -> acknowledge -> investigate -> resolve -> close -> reopen.
	steps := []struct {
		path      string
		body      string
		wantState models.IncidentState
	}{
		{"/assign", `{"assignee":"bob","actor":"alice","note":"on-call"}`, models.StateOpen},
		{"/acknowledge", `{"actor":"bob"}`, models.StateAcknowledged},
		{"/investigate", `{"actor":"bob","note":"checking heap"}`, models.StateInvestigating},
		{"/resolve", `{"actor":"bob","note":"restarted"}`, models.StateResolved},
		{"/close", `{"actor":"alice"}`, models.StateClosed},
		{"/reopen", `{"actor":"alice","note":"reoccurred"}`, models.StateOpen},
	}
	for _, st := range steps {
		rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+st.path, st.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d: %s", st.path, rec.Code, rec.Body.String())
		}
		var updated models.Incident
		if err := json.NewDecoder(rec.Body).Decode(&updated); err != nil {
			t.Fatalf("decode %s: %v", st.path, err)
		}
		if updated.State != st.wantState {
			t.Fatalf("%s got state %s, want %s", st.path, updated.State, st.wantState)
		}
	}

	// Reopen without note should return 400 after resolving again.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/resolve", `{"actor":"bob"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-resolve expected 200, got %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/reopen", `{"actor":"alice"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reopen without note expected 400, got %d", rec.Code)
	}

	// List filter should find the resolved worker incident.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/incidents?state=resolved&service=worker", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list expected 200, got %d", rec.Code)
	}
	var listed []models.Incident
	if err := json.NewDecoder(rec.Body).Decode(&listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != inc.ID {
		t.Fatalf("unexpected list result: %+v", listed)
	}

	// Audit trail must contain 1 create + 6 lifecycle steps + 1 re-resolve = 8 entries.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/incidents/"+inc.ID+"/audit", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("audit expected 200, got %d", rec.Code)
	}
	var entries []models.AuditEntry
	if err := json.NewDecoder(rec.Body).Decode(&entries); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if len(entries) != 8 {
		t.Fatalf("expected 8 audit entries, got %d", len(entries))
	}

	// Missing incident returns 404.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/incidents/does-not-exist", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing get expected 404, got %d", rec.Code)
	}

	// Prometheus counter should include the created SEV-1 incident.
	rec = doJSON(t, router, http.MethodGet, "/actuator/prometheus", "")
	if !strings.Contains(rec.Body.String(), `agenty_incident_classified_total{application="agenty-triage-agent",service="worker",severity="SEV-1"} 1`) {
		t.Fatalf("expected worker SEV-1 counter in metrics:\n%s", rec.Body.String())
	}
}

func TestParticipantsAPI(t *testing.T) {
	router := NewRouter(incident.NewMemoryStore())

	rec := doJSON(t, router, http.MethodPost, "/api/v1/incidents",
		`{"title":"slow query","service":"db","environment":"prod","actor":"alice"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var inc models.Incident
	if err := json.NewDecoder(rec.Body).Decode(&inc); err != nil {
		t.Fatalf("decode incident: %v", err)
	}

	// Add an AI co-programmer participant.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/participants",
		`{"identity":"agent:agenty-helper","role":"co-programmer","actor":"alice","note":"diagnosis"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add participant expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var p models.Participant
	if err := json.NewDecoder(rec.Body).Decode(&p); err != nil {
		t.Fatalf("decode participant: %v", err)
	}

	// Duplicate (identity, role) returns 409 Conflict.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/participants",
		`{"identity":"agent:agenty-helper","role":"co-programmer","actor":"alice"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate participant expected 409, got %d", rec.Code)
	}

	// Invalid role returns 400 Bad Request.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/incidents/"+inc.ID+"/participants",
		`{"identity":"bob","role":"invalid","actor":"alice"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid role expected 400, got %d", rec.Code)
	}

	// List participants.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/incidents/"+inc.ID+"/participants", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list participants expected 200, got %d", rec.Code)
	}
	var listed []models.Participant
	if err := json.NewDecoder(rec.Body).Decode(&listed); err != nil {
		t.Fatalf("decode participants: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != p.ID {
		t.Fatalf("unexpected participants list: %+v", listed)
	}

	// Delete participant with actor/note query parameters.
	rec = doJSON(t, router, http.MethodDelete, "/api/v1/incidents/"+inc.ID+"/participants/"+p.ID+"?actor=alice&note=done", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete participant expected 204, got %d: %s", rec.Code, rec.Body.String())
	}

	// Deleting again returns 404 Not Found.
	rec = doJSON(t, router, http.MethodDelete, "/api/v1/incidents/"+inc.ID+"/participants/"+p.ID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing delete expected 404, got %d", rec.Code)
	}
}
