package httpx

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestErrorPages(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /only-get", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /gone", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "The mailbox was deleted.", http.StatusGone)
	})
	mux.HandleFunc("GET /notfound", http.NotFound)
	mux.HandleFunc("GET /json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
	})
	mux.HandleFunc("GET /bare", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	mux.HandleFunc("GET /created", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("made"))
	})
	page := func(w http.ResponseWriter, r *http.Request, status int, msg string) bool {
		if !WantsHTML(r) {
			return false
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "<h1>%d</h1><p>%s</p>", status, msg)
		return true
	}
	h := Chain(mux, ErrorPages(page), Recover(slog.New(slog.DiscardHandler)))

	for _, c := range []struct {
		method, path, accept string
		status               int
		ct, body             string
	}{
		{"GET", "/nope", "text/html", 404, "text/html; charset=utf-8", "<h1>404</h1><p></p>"},
		{"POST", "/only-get", "text/html,application/xhtml+xml", 405, "text/html; charset=utf-8", "<h1>405</h1><p></p>"},
		{"GET", "/gone", "text/html", 410, "text/html; charset=utf-8", "<h1>410</h1><p>The mailbox was deleted.</p>"},
		{"GET", "/notfound", "text/html", 404, "text/html; charset=utf-8", "<h1>404</h1><p></p>"},
		{"GET", "/bare", "text/html", 401, "text/html; charset=utf-8", "<h1>401</h1><p></p>"},
		{"GET", "/panic", "text/html", 500, "text/html; charset=utf-8", "<h1>500</h1><p></p>"},
		{"GET", "/json", "text/html", 400, "application/json", "{\"error\":\"invalid_request\"}\n"},
		{"GET", "/created", "text/html", 201, "text/plain", "made"},
		{"GET", "/only-get", "text/html", 200, "text/plain; charset=utf-8", "ok"},
		{"GET", "/gone", "application/json", 410, "text/plain; charset=utf-8", "The mailbox was deleted.\n"},
		{"GET", "/nope", "", 404, "text/plain; charset=utf-8", "404 page not found\n"},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if c.accept != "" {
			req.Header.Set("Accept", c.accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status || rec.Header().Get("Content-Type") != c.ct || rec.Body.String() != c.body {
			t.Errorf("%s %s (%s): %d %q %q", c.method, c.path, c.accept, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
		if c.status == 405 && rec.Header().Get("Allow") == "" {
			t.Errorf("405 without Allow")
		}
	}

	req := httptest.NewRequest("GET", "/nope", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 || rec.Body.String() != "<h1>404</h1><p></p>" {
		t.Errorf("htmx: %d %q", rec.Code, rec.Body.String())
	}
}

func TestHTMXErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	HTMXErrors.ServeHTTP(rec, httptest.NewRequest("GET", "/static/htmx-errors.js", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || etag == "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(rec.Body.String(), "htmx:responseError") {
		t.Fatalf("script: %d %v", rec.Code, rec.Header())
	}
	req := httptest.NewRequest("GET", "/static/htmx-errors.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	HTMXErrors.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d", rec.Code)
	}

	// An ErrorPage answering htmx with the text, the page for the others.
	h := ErrorPages(func(w http.ResponseWriter, r *http.Request, status int, msg string) bool {
		if IsHTMX(r) {
			HTMXErrorText(w, status, "Не найдено")
			return true
		}
		return false
	})(http.NotFoundHandler())
	req = httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("HX-Request", "true")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 || rec.Body.String() != "Не найдено" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("htmx text: %d %q", rec.Code, rec.Body.String())
	}
}
