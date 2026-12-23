package models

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
