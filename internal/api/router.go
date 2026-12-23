package api

import (
	"log/slog"
	"net/http"
	"time"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// NewRouter builds the HTTP router exposing triage and actuator endpoints.
func NewRouter() http.Handler {
	mux := http.NewServeMux()
	triage := NewTriageHandler()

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

	// Incident triage endpoint.
	mux.HandleFunc("POST /api/v1/incidents/triage", triage.TriageIncident)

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
