/**
 * @file internal/api/triage_test.go
 * @brief HTTP tests for stateless triage rules, /actuator/health, /actuator/info, and /actuator/prometheus.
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

func TestTriageRules(t *testing.T) {
	router := NewRouter(incident.NewMemoryStore())

	cases := []struct {
		name     string
		payload  string
		severity string
		category string
	}{
		{"sev1_fatal", `{"service":"auth","logs":"fatal crash","environment":"prod"}`, "SEV-1", "INFRASTRUCTURE_FAILURE"},
		{"sev1_oom", `{"service":"auth","logs":"OOM killed","environment":"prod"}`, "SEV-1", "INFRASTRUCTURE_FAILURE"},
		{"sev2_timeout", `{"service":"db","logs":"upstream timeout","environment":"prod"}`, "SEV-2", "DOWNSTREAM_DEGRADATION"},
		{"sev2_504", `{"service":"gw","logs":"504 gateway error","environment":"prod"}`, "SEV-2", "DOWNSTREAM_DEGRADATION"},
		{"sev3_default", `{"service":"","logs":"minor glitch","environment":"dev"}`, "SEV-3", "TRANSIENT_ANOMALY"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/incidents/triage", bytes.NewBufferString(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", rec.Code)
			}

			var res models.TriageResult
			if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if res.Severity != tc.severity || res.CauseCategory != tc.category {
				t.Fatalf("got (%s, %s), want (%s, %s)", res.Severity, res.CauseCategory, tc.severity, tc.category)
			}
		})
	}

	// Verify actuator prometheus exposes expected counters and unknown service fallback.
	req := httptest.NewRequest(http.MethodGet, "/actuator/prometheus", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("prometheus expected 200, got %d", rec.Code)
	}
	if !strings.Contains(body, `agenty_incident_classified_total{application="agenty-triage-agent",service="unknown",severity="SEV-3"} 1`) {
		t.Fatalf("missing unknown service counter in metrics:\n%s", body)
	}
	if !strings.Contains(body, `agenty_incident_triage_latency_seconds_count{application="agenty-triage-agent"} 5`) {
		t.Fatalf("missing latency count in metrics:\n%s", body)
	}
}

func TestActuatorHealthAndInfo(t *testing.T) {
	router := NewRouter(incident.NewMemoryStore())

	for _, path := range []string{"/actuator/health", "/actuator/info"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d", path, rec.Code)
		}
	}
}
