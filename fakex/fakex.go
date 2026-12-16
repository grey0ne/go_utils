// Package fakex builds fakes of the external services a project talks to (OAuth providers, APIs
// of Google, Yandex, Strava, Telegram …): the same fake answers the Go tests (httptest, Start)
// and the browser tests of a dev site (a dev-only container serving Mux). A project writes a fake
// per service in the test package next to its client (`internal/strava/stravatest`), never in
// the code of the service: see BEST_PRACTICES.md "Fakes of external services".
//
// A fake is a Server — its endpoints on a ServeMux, its state in the fake's own struct — with what
// every fake needs: a journal of the requests (Calls, Count), failures on demand (Fail), JSON
// answers (JSON, Error, ReadJSON), and OAuth 2.0 (OAuth: authorize with PKCE, token, refresh,
// revoke, the tokens checked by the API's handlers).
//
// Handlers run one at a time under the server's lock: the fake's state needs no mutex of its own,
// and a test changes it with Do. A handler must not call Do, Calls or Count (the lock is held).
//
//	type Fake struct {
//		*fakex.Server
//		OAuth      *fakex.OAuth
//		Activities []Activity
//	}
//
//	func New() *Fake {
//		f := &Fake{Server: fakex.New("strava"), OAuth: &fakex.OAuth{ClientID: "id", ClientSecret: "secret"}}
//		f.OAuth.Mount(f.Server, "/oauth")
//		f.HandleFunc("GET /api/v3/athlete/activities", func(w http.ResponseWriter, r *http.Request) {
//			if !f.OAuth.Valid(r) {
//				fakex.Error(w, http.StatusUnauthorized, map[string]any{"message": "Authorization Error"})
//				return
//			}
//			fakex.JSON(w, http.StatusOK, fakex.Page(f.Activities, r, "page", "per_page", 30))
//		})
//		return f
//	}
//
//	// a test
//	f := stravatest.New().Start(t)
//	client := strava.New(f.URL+"/oauth", f.URL+"/api/v3", f.Client())
//	f.Fail("GET /api/v3/athlete/activities", 1, http.StatusTooManyRequests, nil)
//	f.Do(func() { f.Activities = append(f.Activities, a) })
//	if f.Count("GET /api/v3/athlete/activities") != 2 { … }
package fakex

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Server is a fake of one external service: its endpoints, the journal of its requests and the
// failures to answer. Create it with New, register the endpoints with Handle/HandleFunc, then
// Start it for a Go test or serve it with Mux in a dev container.
type Server struct {
	// Name of the service ("strava"): its path in Mux and in the errors of unknown endpoints.
	Name string
	// URL the fake is reached at, without a trailing slash: set by Start (the httptest server) or
	// Mux (the dev container's base + "/" + Name). Endpoints that put their own URL into an answer
	// (a next page, a redirect) read it.
	URL string

	mux      *http.ServeMux
	mu       sync.Mutex
	calls    []Call
	failures []failure
	srv      *httptest.Server
}

// Call is a request the fake got.
type Call struct {
	Method string `json:"method"`
	// Path as sent (escaped), Query the raw query.
	Path  string `json:"path"`
	Query string `json:"query,omitempty"`
	// Pattern of the endpoint that matched ("GET /api/v3/athlete"), "" for an unknown one.
	Pattern string      `json:"pattern"`
	Header  http.Header `json:"-"`
	Body    []byte      `json:"-"`
	// Status the fake answered.
	Status int `json:"status"`
}

// Form of a call's body (application/x-www-form-urlencoded), nil when it is not one.
func (c Call) Form() url.Values {
	v, err := url.ParseQuery(string(c.Body))
	if err != nil {
		return nil
	}
	return v
}

type failure struct {
	pattern string
	times   int
	status  int
	body    any
}

// New creates the fake of a service.
func New(name string) *Server {
	return &Server{Name: name, mux: http.NewServeMux()}
}

// Handle registers an endpoint: a ServeMux pattern with the method ("GET /v1/items/{id}").
func (s *Server) Handle(pattern string, h http.Handler) { s.mux.Handle(pattern, h) }

// HandleFunc registers an endpoint's function.
func (s *Server) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	s.mux.HandleFunc(pattern, h)
}

// Start serves the fake on a local httptest server closed with the test, and sets URL.
func (s *Server) Start(t testing.TB) *Server {
	t.Helper()
	s.srv = httptest.NewServer(s)
	t.Cleanup(s.srv.Close)
	s.URL = s.srv.URL
	return s
}

// Client of the started fake (http.DefaultClient's behaviour; the client under test may use any).
func (s *Server) Client() *http.Client {
	if s.srv == nil {
		return http.DefaultClient
	}
	return s.srv.Client()
}

// Do runs fn under the fake's lock: a test changes or reads the fake's state with it.
func (s *Server) Do(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

// Calls the fake got so far, in order (the journal's own endpoints left out).
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Count of the calls to an endpoint's pattern ("GET /api/v3/athlete"); "" counts every call.
func (s *Server) Count(pattern string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if pattern == "" || c.Pattern == pattern {
			n++
		}
	}
	return n
}

// Reset forgets the calls and the pending failures.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls, s.failures = nil, nil
}

// Fail makes the next times calls of an endpoint's pattern ("" any endpoint) answer status with
// body as JSON (nil: {"error": <the status text>}) instead of the endpoint; times < 0: until Reset.
// Failures are used in the order they were added.
func (s *Server) Fail(pattern string, times, status int, body any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, failure{pattern, times, status, body})
}

// ServeHTTP records the call, answers an injected failure or the endpoint (under the lock), and a
// JSON 404 naming the fake for an unknown endpoint. GET /_fake/calls answers the journal and
// POST /_fake/reset resets it: what a browser test of a dev site checks.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/_fake/calls":
		JSON(w, http.StatusOK, s.Calls())
		return
	case r.Method == http.MethodPost && r.URL.Path == "/_fake/reset":
		s.Reset()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	_, pattern := s.mux.Handler(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	if f := s.failure(pattern); f != nil {
		b := f.body
		if b == nil {
			b = map[string]string{"error": http.StatusText(f.status)}
		}
		JSON(rec, f.status, b)
	} else if pattern == "" {
		Error(rec, http.StatusNotFound, map[string]string{"error": "fake " + s.Name + ": no endpoint " + r.Method + " " + r.URL.Path})
	} else {
		s.mux.ServeHTTP(rec, r)
	}
	s.calls = append(s.calls, Call{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Pattern: pattern,
		Header: r.Header.Clone(), Body: body, Status: rec.status})
}

// failure takes the first pending failure of the pattern (under the lock).
func (s *Server) failure(pattern string) *failure {
	for i := range s.failures {
		f := &s.failures[i]
		if f.pattern != "" && f.pattern != pattern {
			continue
		}
		out := *f
		if f.times > 0 {
			if f.times--; f.times == 0 {
				s.failures = slices.Delete(s.failures, i, i+1)
			}
		}
		return &out
	}
	return nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// Mux serves fakes in a dev container (a project's `cmd/fakes`, deploy.json environments ["dev"]):
// each under /<Name>/ with its URL set to base + "/" + Name, so the dev site's settings point at
// them (STRAVA_API_URL=http://<project>-fakes:8080/strava/api/v3).
func Mux(base string, fakes ...*Server) http.Handler {
	mux := http.NewServeMux()
	base = strings.TrimRight(base, "/")
	for _, f := range fakes {
		f.URL = base + "/" + f.Name
		mux.Handle("/"+f.Name+"/", http.StripPrefix("/"+f.Name, f))
	}
	return mux
}

// ---- answers ----

// JSON writes v as a JSON answer with the status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Error writes an error answer: the service's own error body (as the real one shapes it).
func Error(w http.ResponseWriter, status int, body any) { JSON(w, status, body) }

// ReadJSON decodes the request's JSON body into v; a fake answers 400 on its error as the real
// service would.
func ReadJSON(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }

// Page of a list by a 1-based page number and a page size in the query (pageParam, sizeParam;
// size default def): the paging of most APIs. An empty slice past the end.
func Page[T any](list []T, r *http.Request, pageParam, sizeParam string, def int) []T {
	page, _ := strconv.Atoi(r.URL.Query().Get(pageParam))
	size, _ := strconv.Atoi(r.URL.Query().Get(sizeParam))
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = def
	}
	from := min((page-1)*size, len(list))
	to := min(from+size, len(list))
	out := make([]T, to-from) // [] in JSON, never null
	copy(out, list[from:to])
	return out
}
