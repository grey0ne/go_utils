// Package metricsx exposes a service's metrics in the Prometheus text format for the metrics
// project's VictoriaMetrics, which scrapes them over the stack network.
//
// app.Main serves them for the "serve" command on METRICS_ADDR (default ":9090"; "off" disables):
// a port of its own, never the service's HTTP port, because the balancer routes that one to the
// world. Nothing else listens there. Always present: go_* and process_* of the runtime and
// app_version_info{version="$PROJECT_VERSION"} 1. A service adds:
//
//   - HTTP: HTTP as the outermost middleware and Routes around every ServeMux (the route label is
//     the mux's pattern, never the raw path: http_requests_total{route,method,status},
//     http_request_duration_seconds{route,method}, a VictoriaMetrics histogram (vmrange buckets,
//     histogram_quantile works on it));
//   - Postgres: Pool(name, pool) — db_pool_* of pgxpool's statistics; Query — db_query_* by the
//     query's name, recorded by the tracer of the db package (db.Query and the others name them);
//   - background tasks: TaskDone(ctx, task, err) after every run — background_task_*;
//   - its own metrics with github.com/VictoriaMetrics/metrics (metrics.GetOrCreateCounter(
//     `money_imports_total{bank="kaspi"}`).Inc()): the default set is what Handler writes.
//
// Label values come from a fixed set (patterns, methods, statuses), never from the request as
// such: every distinct value is a series of its own.
package metricsx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/VictoriaMetrics/metrics"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultAddr: where Serve listens without METRICS_ADDR. Inside the service's container: other
// containers of the stack network reach it by the service name, the balancer never routes it.
const DefaultAddr = ":9090"

// Addr is METRICS_ADDR or DefaultAddr; "" when it is "off".
func Addr() string {
	addr := strings.TrimSpace(os.Getenv("METRICS_ADDR"))
	switch addr {
	case "":
		return DefaultAddr
	case "off":
		return ""
	}
	return addr
}

func init() {
	version := os.Getenv("PROJECT_VERSION")
	if version == "" {
		version = "unknown"
	}
	name := `app_version_info{version="` + escape(version) + `"}`
	metrics.RegisterMetricsWriter(func(w io.Writer) { metrics.WriteGaugeUint64(w, name, 1) })
}

// Handler writes every metric of the process: runtime, process, the default set of
// github.com/VictoriaMetrics/metrics and the registered writers (Pool).
var Handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	metrics.WritePrometheus(w, true)
})

// Serve answers GET /metrics on addr until ctx is cancelled. app.Main runs it beside the "serve"
// command; a failure (the port taken) is logged, never fatal: metrics are not worth an outage.
func Serve(ctx context.Context, addr string, log *slog.Logger) {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", Handler)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Info("metrics listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Warn("metrics server stopped", "addr", addr, "err", err)
	}
}

// Pool exposes the statistics of a pgx pool with the label pool=name: db_pool_conns{state}
// (acquired, idle, constructing), db_pool_max_conns, and the counters db_pool_acquires_total,
// db_pool_empty_acquires_total (had to wait for a connection), db_pool_canceled_acquires_total,
// db_pool_acquire_wait_seconds_total. Call it once per pool.
func Pool(name string, pool *pgxpool.Pool) {
	l := `pool="` + escape(name) + `"`
	metrics.RegisterMetricsWriter(func(w io.Writer) {
		s := pool.Stat()
		metrics.WriteGaugeUint64(w, `db_pool_conns{`+l+`,state="acquired"}`, uint64(s.AcquiredConns()))
		metrics.WriteGaugeUint64(w, `db_pool_conns{`+l+`,state="idle"}`, uint64(s.IdleConns()))
		metrics.WriteGaugeUint64(w, `db_pool_conns{`+l+`,state="constructing"}`, uint64(s.ConstructingConns()))
		metrics.WriteGaugeUint64(w, `db_pool_max_conns{`+l+`}`, uint64(s.MaxConns()))
		metrics.WriteCounterUint64(w, `db_pool_acquires_total{`+l+`}`, uint64(s.AcquireCount()))
		metrics.WriteCounterUint64(w, `db_pool_empty_acquires_total{`+l+`}`, uint64(s.EmptyAcquireCount()))
		metrics.WriteCounterUint64(w, `db_pool_canceled_acquires_total{`+l+`}`, uint64(s.CanceledAcquireCount()))
		metrics.WriteCounterFloat64(w, `db_pool_acquire_wait_seconds_total{`+l+`}`, s.AcquireDuration().Seconds())
	})
}

// queryMetrics: the series of one query name, created once (the hot path is a map lookup).
type queryMetrics struct {
	duration *metrics.Histogram
	rows     *metrics.Counter
}

var queries sync.Map // name → *queryMetrics

// Query records one database query: db_query_duration_seconds{query} (a VictoriaMetrics
// histogram; its _count is the number of queries, its _sum their time), db_query_rows_total{query}
// (rows returned or affected) and, when code is not "", db_query_errors_total{query,code}. name
// and code come from fixed sets (the names written in the code, SQLSTATE codes): the db package's
// tracer calls it.
func Query(name string, d time.Duration, rows int64, code string) {
	m, ok := queries.Load(name)
	if !ok {
		l := `{query="` + escape(name) + `"}`
		m, _ = queries.LoadOrStore(name, &queryMetrics{
			duration: metrics.GetOrCreateHistogram(`db_query_duration_seconds` + l),
			rows:     metrics.GetOrCreateCounter(`db_query_rows_total` + l),
		})
	}
	qm := m.(*queryMetrics)
	qm.duration.Update(d.Seconds())
	if rows > 0 {
		qm.rows.Add(int(rows))
	}
	if code != "" {
		metrics.GetOrCreateCounter(`db_query_errors_total{query="` + escape(name) + `",code="` + escape(code) + `"}`).Inc()
	}
}

// TaskDone records a run of a background task (a periodic sync, a cleanup):
// background_task_runs_total{task,result="ok|error"} and, after a success,
// background_task_last_success_timestamp_seconds{task} (alert when it gets old). A run cut short
// by the shutdown (ctx cancelled) is not counted. task is a fixed name, e.g. "rates_sync".
func TaskDone(ctx context.Context, task string, err error) {
	if ctx.Err() != nil {
		return
	}
	t := escape(task)
	result := "ok"
	if err != nil {
		result = "error"
	} else {
		metrics.GetOrCreateGauge(`background_task_last_success_timestamp_seconds{task="`+t+`"}`, nil).
			Set(float64(time.Now().Unix()))
	}
	metrics.GetOrCreateCounter(`background_task_runs_total{task="` + t + `",result="` + result + `"}`).Inc()
}

// routeKey: the context key of the *route that Routes fills for HTTP.
type routeKey struct{}

type route struct{ pattern string }

// HTTP counts requests and their durations by route, method and status. Put it outermost, so
// the duration covers every other middleware and the status is what the client got, and wrap
// the ServeMuxes in Routes: without a pattern (no mux matched: its 404) the route is "unmatched".
func HTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rt := &route{}
		r = r.WithContext(context.WithValue(r.Context(), routeKey{}, rt))
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			// A panic that reached here still counts (as the 500 net/http answers), then goes on.
			status := sw.status
			if status == 0 {
				status = http.StatusOK
				if v := recover(); v != nil {
					status = http.StatusInternalServerError
					defer panic(v)
				}
			}
			observe(rt.pattern, r.Method, status, time.Since(start))
		}()
		next.ServeHTTP(sw, r)
	})
}

// SetRoute reports the route of the request to HTTP, for routers other than ServeMux (chi: a
// middleware calling SetRoute(r.Context(), chi.RouteContext(r.Context()).RoutePattern()) after
// next). Like Routes, the first pattern set wins; "" is ignored.
func SetRoute(ctx context.Context, pattern string) {
	if rt, ok := ctx.Value(routeKey{}).(*route); ok && rt.pattern == "" && pattern != "" {
		rt.pattern = pattern
	}
}

// Routes reports the pattern of the request mux matched to HTTP. Wrap every ServeMux (or any
// handler that sets Request.Pattern): with nested muxes the innermost match wins ("GET
// /accounts/{id}", not the outer "/").
func Routes(mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServeMux sets r.Pattern on this very request; deferred, so a panic keeps its route.
		defer func() { SetRoute(r.Context(), r.Pattern) }()
		mux.ServeHTTP(w, r)
	})
}

func observe(pattern, method string, status int, d time.Duration) {
	routeLabel := "unmatched"
	if pattern != "" {
		// "GET /accounts/{id}" → "/accounts/{id}": the method is a label of its own.
		if _, path, ok := strings.Cut(pattern, " "); ok {
			pattern = path
		}
		routeLabel = escape(pattern)
	}
	m := methodLabel(method)
	metrics.GetOrCreateCounter(fmt.Sprintf(`http_requests_total{route="%s",method="%s",status="%d"}`,
		routeLabel, m, status)).Inc()
	metrics.GetOrCreateHistogram(fmt.Sprintf(`http_request_duration_seconds{route="%s",method="%s"}`,
		routeLabel, m)).Update(d.Seconds())
}

// methodLabel keeps the standard methods; anything else (a client's invention) is "other".
func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions:
		return m
	}
	return "other"
}

// escape makes a label value of the text format: backslash, quote and newline escaped.
func escape(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer (flush, hijack).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
