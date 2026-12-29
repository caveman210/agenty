/**
 * @file internal/api/triage.go
 * @brief Stateless 3-rule log classifier and Prometheus text-format metrics exporter.
 * @details File layout:
 *          1. TriageHandler state and constructor (mutex-guarded counter + histogram).
 *          2. classifyLogs: shared deterministic SEV-1/SEV-2/SEV-3 rules (reused by IncidentHandler.Create).
 *          3. TriageIncident: POST /api/v1/incidents/triage HTTP handler.
 *          4. recordMetrics & PrometheusMetrics: GET /actuator/prometheus exporter.
 */
package api

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agenty/internal/models"
)

// --- 1. Metrics state and constructor ---

const appName = "agenty-triage-agent"

var latencyBuckets = []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1.0, 5.0}

type metricKey struct {
	service  string
	severity string
}

// TriageHandler classifies incident payloads and records Prometheus metrics.
type TriageHandler struct {
	mu           sync.Mutex
	classified   map[metricKey]float64
	bucketCounts []uint64
	latencySum   float64
	latencyCount uint64
}

// NewTriageHandler initializes a TriageHandler with empty metric collectors.
func NewTriageHandler() *TriageHandler {
	return &TriageHandler{
		classified:   make(map[metricKey]float64),
		bucketCounts: make([]uint64, len(latencyBuckets)),
	}
}

// --- 2. Deterministic classifier ---

// classifyLogs applies the 3 deterministic triage rules to log text.
func classifyLogs(logs string) (severity, category, action string) {
	log := strings.ToUpper(logs)
	if strings.Contains(log, "FATAL") || strings.Contains(log, "OOM") || strings.Contains(log, "PANIC") {
		return "SEV-1", "INFRASTRUCTURE_FAILURE", "Trigger automated container restart and notify on-call SRE via PagerDuty."
	}
	if strings.Contains(log, "TIMEOUT") || strings.Contains(log, "504") || strings.Contains(log, "DEADLOCK") {
		return "SEV-2", "DOWNSTREAM_DEGRADATION", "Scale upstream replicas and inspect downstream connection pools."
	}
	return "SEV-3", "TRANSIENT_ANOMALY", "Route to service backlog; monitor error budget depletion rate."
}

// --- 3. Triage HTTP handler ---

// TriageIncident handles POST /api/v1/incidents/triage using the 3 deterministic rules.
func (h *TriageHandler) TriageIncident(w http.ResponseWriter, r *http.Request) {
	var payload models.IncidentPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	start := time.Now()
	severity, category, action := classifyLogs(payload.Logs)

	duration := time.Since(start)
	service := payload.Service
	if service == "" {
		service = "unknown"
	}

	h.recordMetrics(service, severity, duration)

	result := models.TriageResult{
		Severity:            severity,
		CauseCategory:       category,
		ActionRec:           action,
		InterferenceLatency: float64(duration.Nanoseconds()) / 1_000_000.0,
	}
	writeJSON(w, http.StatusOK, result)
}

// --- 4. Metrics recording and exposition ---

func (h *TriageHandler) recordMetrics(service, severity string, duration time.Duration) {
	secs := duration.Seconds()

	h.mu.Lock()
	defer h.mu.Unlock()

	h.classified[metricKey{service: service, severity: severity}]++
	h.latencyCount++
	h.latencySum += secs
	for i, bound := range latencyBuckets {
		if secs <= bound {
			h.bucketCounts[i]++
		}
	}
}

// PrometheusMetrics renders metrics in Prometheus text exposition format.
func (h *TriageHandler) PrometheusMetrics(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()

	var b strings.Builder

	b.WriteString("# HELP agenty_incident_triage_latency_seconds Latency incurred during incident payload classification\n")
	b.WriteString("# TYPE agenty_incident_triage_latency_seconds histogram\n")
	for i, bound := range latencyBuckets {
		fmt.Fprintf(&b, "agenty_incident_triage_latency_seconds_bucket{application=%q,le=%q} %d\n",
			appName, strconv.FormatFloat(bound, 'f', -1, 64), h.bucketCounts[i])
	}
	fmt.Fprintf(&b, "agenty_incident_triage_latency_seconds_bucket{application=%q,le=\"+Inf\"} %d\n",
		appName, h.latencyCount)
	fmt.Fprintf(&b, "agenty_incident_triage_latency_seconds_sum{application=%q} %g\n",
		appName, h.latencySum)
	fmt.Fprintf(&b, "agenty_incident_triage_latency_seconds_count{application=%q} %d\n",
		appName, h.latencyCount)

	b.WriteString("# HELP agenty_incident_classified_total Total number of classified incidents\n")
	b.WriteString("# TYPE agenty_incident_classified_total counter\n")

	keys := make([]metricKey, 0, len(h.classified))
	for k := range h.classified {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].service != keys[j].service {
			return keys[i].service < keys[j].service
		}
		return keys[i].severity < keys[j].severity
	})
	for _, k := range keys {
		fmt.Fprintf(&b, "agenty_incident_classified_total{application=%q,service=%q,severity=%q} %g\n",
			appName, k.service, k.severity, h.classified[k])
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
