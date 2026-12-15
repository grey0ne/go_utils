package httpx

import (
	"encoding/json"
	"net/http"
)

// WriteJSON writes v as the JSON answer with the status, never cached (the answers of APIs to
// apps and scripts).
func WriteJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// JSONError is the JSON of a refused API request: {"error": code, "message": message}; code is a
// fixed identifier the client acts on ("invalid_request", "unauthorized"), message is for people.
func JSONError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]string{"error": code, "message": message})
}
