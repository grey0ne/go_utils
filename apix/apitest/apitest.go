// Package apitest calls a project's JSON API (apix) in its tests.
//
//	var task Task
//	apitest.Do(t, h, "GET", "/api/tasks/"+id, token, nil, &task) // 200
//	if e := apitest.Fail(t, h, "GET", "/api/tasks/"+other, token, nil); e.Error != "not_found" { … }
package apitest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Error is the JSON of a refused request.
type Error struct {
	Status  int               `json:"-"`
	Error   string            `json:"error"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields"`
}

// Request runs one request against the handler (token "": none; body: JSON-encoded unless it is
// a []byte or nil): the recorded answer.
func Request(t testing.TB, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// Do runs the request expecting a 2xx; the answer is decoded into out (nil: ignored). The status.
func Do(t testing.TB, h http.Handler, method, path, token string, body, out any) int {
	t.Helper()
	w := Request(t, h, method, path, token, body)
	if w.Code/100 != 2 {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: the answer %q: %v", method, path, w.Body, err)
		}
	}
	return w.Code
}

// Fail runs the request expecting a refusal: its JSON error with the status.
func Fail(t testing.TB, h http.Handler, method, path, token string, body any) Error {
	t.Helper()
	w := Request(t, h, method, path, token, body)
	if w.Code/100 == 2 {
		t.Fatalf("%s %s: %d, a refusal was expected: %s", method, path, w.Code, w.Body)
	}
	var e Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("%s %s: %d, not a JSON error: %q", method, path, w.Code, w.Body)
	}
	e.Status = w.Code
	return e
}
