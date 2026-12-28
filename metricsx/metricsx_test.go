package metricsx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func scrape(t *testing.T) string {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("scrape: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	return rec.Body.String()
}

func TestHTTP(t *testing.T) {
	inner := http.NewServeMux()
	inner.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "нет", http.StatusNotFound)
	})
	inner.HandleFunc("POST /boom", func(http.ResponseWriter, *http.Request) { panic("boom") })
	root := http.NewServeMux()
	root.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	root.Handle("/things/", Routes(inner))
	root.Handle("/boom", Routes(inner))
	// A middleware between HTTP and the muxes that copies the request (as sessions do).
	copying := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), struct{}{}, 1)))
		})
	}
	h := HTTP(copying(Routes(root)))

	do := func(method, path string) {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}
	do("GET", "/health")
	do("GET", "/things/1")
	do("GET", "/things/2")
	do("GET", "/nowhere/123")
	do("BREW", "/nowhere/456")
	do("POST", "/boom")

	out := scrape(t)
	for _, want := range []string{
		`http_requests_total{route="/health",method="GET",status="200"} 1`,
		`http_requests_total{route="/things/{id}",method="GET",status="404"} 2`,
		`http_requests_total{route="unmatched",method="GET",status="404"} 1`,
		`http_requests_total{route="unmatched",method="other",status="404"} 1`,
		`http_requests_total{route="/boom",method="POST",status="500"} 1`,
		`http_request_duration_seconds_count{route="/things/{id}",method="GET"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	// The labels only: a duration's digits may hold "123" too.
	if strings.Contains(out, "/nowhere") || strings.Contains(out, `"/things/1"`) || strings.Contains(out, `"/things/2"`) {
		t.Errorf("raw paths in labels:\n%s", out)
	}
}

func TestHTTPRepanics(t *testing.T) {
	h := HTTP(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v", v)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

func TestPoolAndRuntime(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?pool_max_conns=3")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	Pool(`main"db`, pool)
	out := scrape(t)
	for _, want := range []string{
		`db_pool_max_conns{pool="main\"db"} 3`,
		`db_pool_conns{pool="main\"db",state="idle"} 0`,
		`db_pool_acquires_total{pool="main\"db"} 0`,
		`app_version_info{version="unknown"} 1`,
		"go_goroutines ",
		"process_resident_memory_bytes ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestAddr(t *testing.T) {
	t.Setenv("METRICS_ADDR", "")
	if Addr() != DefaultAddr {
		t.Fatal(Addr())
	}
	t.Setenv("METRICS_ADDR", "off")
	if Addr() != "" {
		t.Fatal(Addr())
	}
	t.Setenv("METRICS_ADDR", ":9191")
	if Addr() != ":9191" {
		t.Fatal(Addr())
	}
}

func TestTaskDone(t *testing.T) {
	ctx := context.Background()
	TaskDone(ctx, "sync", nil)
	TaskDone(ctx, "sync", context.DeadlineExceeded)
	TaskDone(ctx, "failing", context.DeadlineExceeded)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	TaskDone(cancelled, "sync", context.Canceled)
	out := scrape(t)
	for _, want := range []string{
		`background_task_runs_total{task="sync",result="ok"} 1`,
		`background_task_runs_total{task="sync",result="error"} 1`,
		`background_task_last_success_timestamp_seconds{task="sync"} `,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(out, `background_task_last_success_timestamp_seconds{task="failing"}`) {
		t.Error("a failing task has a success time")
	}
}

func TestSetRoute(t *testing.T) {
	h := HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetRoute(r.Context(), "/users/{id}")
		SetRoute(r.Context(), "/ignored")
		w.WriteHeader(http.StatusAccepted)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PUT", "/users/42", nil))
	SetRoute(context.Background(), "/no-op") // outside HTTP: nothing to set
	if out := scrape(t); !strings.Contains(out, `http_requests_total{route="/users/{id}",method="PUT",status="202"} 1`) {
		t.Errorf("route not set:\n%s", out)
	}
}
