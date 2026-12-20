package httpx

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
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

func TestCSPReporting(t *testing.T) {
	for dsn, want := range map[string]string{
		"https://abc123@o42.ingest.sentry.io/4507": "https://o42.ingest.sentry.io/api/4507/security/?sentry_environment=production&sentry_key=abc123&sentry_release=1.2",
		"https://k@sentry.example.com/sub/7/":      "https://sentry.example.com/sub/api/7/security/?sentry_environment=production&sentry_key=k&sentry_release=1.2",
		"":                                         "",
		"https://o42.ingest.sentry.io/1":           "",
		"https://k@host/notanumber":                "",
		"ftp://k@host/1":                           "",
	} {
		if got := CSPReportURL(dsn, "", "1.2"); got != want {
			t.Errorf("%q: %s", dsn, got)
		}
	}
	t.Setenv("SENTRY_DSN", "https://abc@o1.ingest.sentry.io/9")
	t.Setenv("SENTRY_ENVIRONMENT", "staging")
	t.Setenv("PROJECT_VERSION", "")
	resetReport := func() {
		cspReport = sync.OnceValue(func() string {
			return CSPReportURL(os.Getenv("SENTRY_DSN"), os.Getenv("SENTRY_ENVIRONMENT"), os.Getenv("PROJECT_VERSION"))
		})
	}
	resetReport()
	defer resetReport()
	rec := httptest.NewRecorder()
	SecurityHeaders("default-src 'self';")(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	report := "https://o1.ingest.sentry.io/api/9/security/?sentry_environment=staging&sentry_key=abc"
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'self'; report-uri "+report+"; report-to csp" {
		t.Fatal(got)
	}
	if got := rec.Header().Get("Reporting-Endpoints"); got != `csp="`+report+`"` {
		t.Fatal(got)
	}
	t.Setenv("SENTRY_DSN", "")
	resetReport()
	rec = httptest.NewRecorder()
	SecurityHeaders("default-src 'self'")(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Header().Get("Content-Security-Policy") != "default-src 'self'" || rec.Header().Get("Reporting-Endpoints") != "" {
		t.Fatal(rec.Header())
	}
}
