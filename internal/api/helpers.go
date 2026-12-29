/**
 * @file internal/api/helpers.go
 * @brief Shared HTTP JSON encoding/decoding helpers for internal/api handlers.
 * @details Enforces Content-Type: application/json and a 1 MB request body limit
 *          (maxRequestBodySize) via http.MaxBytesReader.
 */
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const maxRequestBodySize = 1 << 20

// writeJSON writes a JSON response with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes a JSON error response with the given HTTP status code.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decodeJSON validates Content-Type and decodes the request body into v.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	ct := r.Header.Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		return fmt.Errorf("Content-Type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)
	return json.NewDecoder(r.Body).Decode(v)
}
