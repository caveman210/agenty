/**
 * @file internal/api/router.go
 * @brief HTTP route table and request-logging middleware.
 * @details Receives an incident.Store from app.New, wraps it in incident.Service,
 *          and registers all actuator, triage, and Slice 1 incident lifecycle routes.
 *          Wiring: app.New -> api.NewRouter(store) -> requestLogger(mux).
 */
package api

import (
	"log/slog"
	"net/http"
	"time"

	"agenty/internal/incident"
	"agenty/internal/models"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// NewRouter builds the HTTP router exposing triage, incident core, and actuator endpoints.
func NewRouter(store incident.Store) http.Handler {
	mux := http.NewServeMux()
	triage := NewTriageHandler()
	incidents := NewIncidentHandler(incident.NewService(store), triage)

	// Actuator health endpoint.
	mux.HandleFunc("GET /actuator/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "UP"})
	})

	// Actuator info endpoint.
	mux.HandleFunc("GET /actuator/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"app": map[string]string{"name": appName},
		})
	})

	// Actuator prometheus metrics endpoint.
	mux.HandleFunc("GET /actuator/prometheus", triage.PrometheusMetrics)

	// Existing stateless triage endpoint.
	mux.HandleFunc("POST /api/v1/incidents/triage", triage.TriageIncident)

	// Slice 1 incident lifecycle endpoints (unauthenticated for now).
	mux.HandleFunc("POST /api/v1/incidents", incidents.Create)
	mux.HandleFunc("GET /api/v1/incidents", incidents.List)
	mux.HandleFunc("GET /api/v1/incidents/{id}", incidents.Get)
	mux.HandleFunc("POST /api/v1/incidents/{id}/assign", incidents.Assign)
	mux.HandleFunc("POST /api/v1/incidents/{id}/acknowledge", incidents.Transition(models.StateAcknowledged))
	mux.HandleFunc("POST /api/v1/incidents/{id}/investigate", incidents.Transition(models.StateInvestigating))
	mux.HandleFunc("POST /api/v1/incidents/{id}/resolve", incidents.Transition(models.StateResolved))
	mux.HandleFunc("POST /api/v1/incidents/{id}/close", incidents.Transition(models.StateClosed))
	mux.HandleFunc("POST /api/v1/incidents/{id}/reopen", incidents.Transition(models.StateOpen))
	mux.HandleFunc("GET /api/v1/incidents/{id}/audit", incidents.Audit)
	mux.HandleFunc("POST /api/v1/incidents/{id}/participants", incidents.AddParticipant)
	mux.HandleFunc("GET /api/v1/incidents/{id}/participants", incidents.ListParticipants)
	mux.HandleFunc("DELETE /api/v1/incidents/{id}/participants/{participantID}", incidents.RemoveParticipant)

	return requestLogger(mux)
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		slog.Info("http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
		)
	})
}
