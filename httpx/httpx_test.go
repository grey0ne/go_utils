package httpx

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		"": "/", "/": "/", "/accounts/1?x=2": "/accounts/1?x=2",
		"//evil.example": "/", "https://evil.example": "/", "/\\evil.example": "/", "/a\r\nb": "/",
		"/a\x00b": "/", "/a\x7fb": "/", "/%zz": "/", "/путь?q=1#x": "/путь?q=1#x", "/a/b%20c": "/a/b%20c",
	} {
		if got := LocalPath(in, "/"); got != want {
			t.Errorf("LocalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMiddleware(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic("boom")
		}
		w.WriteHeader(http.StatusTeapot)
	}), Recover(log), LogRequests(log, "/health"), SecurityHeaders(StrictCSP))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/panic", nil))
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Security-Policy") != StrictCSP {
		t.Fatalf("panic: %d %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusTeapot || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("ok: %d", rec.Code)
	}
}

func TestServeAsNodeNeedsAToken(t *testing.T) {
	t.Setenv("NODE_URL", "http://proxy:7070/node")
	t.Setenv("NODE_TOKEN", "")
	t.Setenv("BUS_TOKEN", "")
	if err := Serve(context.Background(), ":0", http.NotFoundHandler(), slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("NODE_URL without a token accepted")
	}
}

func TestValidUTF8(t *testing.T) {
	h := ValidUTF8(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for target, want := range map[string]int{
		"/topics/велосипед": http.StatusOK,
		"/%D0%B2?q=%D0%B2":  http.StatusOK,
		"/%C0":              http.StatusBadRequest,
		"/a%00b":            http.StatusBadRequest,
		"/s?q=%C0":          http.StatusBadRequest,
		"/s?q=%zz":          http.StatusOK, // a malformed query: left to the handler
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != want {
			t.Errorf("%s: %d", target, rec.Code)
		}
	}
}
