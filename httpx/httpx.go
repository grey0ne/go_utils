// Package httpx holds the HTTP plumbing every service repeats: security headers, request log,
// panic recovery, graceful serving and safe redirects.
package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/grey0ne/go_utils/nodex"
)

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middlewares so that the first one is the outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// StrictCSP is the base CSP with images from anywhere over HTTPS.
//
// Deprecated: build the policy with CSP (CSP{Img: []string{"https:"}}.String()).
var StrictCSP = CSP{Img: []string{"https:"}}.String()

// SecurityHeaders sets the security headers of every answer and the page's CSP. With SENTRY_DSN set
// the CSP reports its violations to the Sentry project of the service (its security endpoint, with
// SENTRY_ENVIRONMENT and PROJECT_VERSION): report-uri and report-to, a Reporting-Endpoints header
// named "csp". A blocked script, style or image of any page is then an event in Sentry.
func SecurityHeaders(csp string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			if csp != "" {
				SetCSP(h, csp)
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "same-origin")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Strict-Transport-Security", "max-age=31536000")
			next.ServeHTTP(w, r)
		})
	}
}

// SetCSP sets a page's Content-Security-Policy with the reporting of SecurityHeaders (for a project
// that sets the CSP of its pages itself). A policy of the users' own bytes (a sandboxed file) may
// stay a plain Header().Set: its violations are no bug of the site.
func SetCSP(h http.Header, csp string) {
	report := cspReport()
	if report == "" {
		h.Set("Content-Security-Policy", csp)
		return
	}
	h.Set("Content-Security-Policy", strings.TrimRight(strings.TrimSpace(csp), ";")+"; report-uri "+report+"; report-to csp")
	h.Set("Reporting-Endpoints", `csp="`+report+`"`)
}

// cspReport: the report URL of the process's environment (read once; the tests reset it).
var cspReport = sync.OnceValue(func() string {
	return CSPReportURL(os.Getenv("SENTRY_DSN"), os.Getenv("SENTRY_ENVIRONMENT"), os.Getenv("PROJECT_VERSION"))
})

// CSPReportURL is the security endpoint of a Sentry DSN (https://<key>@<host>/<project>): where
// browsers send the CSP reports. "" for no DSN or an invalid one. environment defaults to
// production (as sentryx's).
func CSPReportURL(dsn, environment, release string) string {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || u.User == nil || u.User.Username() == "" || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	i := strings.LastIndexByte(path, '/')
	if i < 0 || path[i+1:] == "" {
		return ""
	}
	project := path[i+1:]
	for _, c := range project {
		if c < '0' || c > '9' {
			return ""
		}
	}
	if environment == "" {
		environment = "production"
	}
	q := url.Values{"sentry_key": {u.User.Username()}, "sentry_environment": {environment}}
	if release != "" {
		q.Set("sentry_release", release)
	}
	return u.Scheme + "://" + u.Host + path[:i] + "/api/" + project + "/security/?" + q.Encode()
}

// StatusWriter records the status code of a response.
type StatusWriter struct {
	http.ResponseWriter
	Status int
}

func (w *StatusWriter) WriteHeader(code int) {
	if w.Status == 0 {
		w.Status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *StatusWriter) Write(b []byte) (int, error) {
	if w.Status == 0 {
		w.Status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer (flush, hijack).
func (w *StatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// LogRequests logs method, path (never the query: it carries codes and tokens), status and
// duration of every request except paths starting with one of quiet (e.g. "/health", "/static/").
func LogRequests(log *slog.Logger, quiet ...string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &StatusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			for _, q := range quiet {
				if strings.HasPrefix(r.URL.Path, q) {
					return
				}
			}
			if sw.Status == 0 {
				sw.Status = http.StatusOK
			}
			log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.Status,
				"duration_ms", time.Since(start).Milliseconds())
		})
	}
}

// ValidUTF8 answers 400 to a request whose path or query is not valid UTF-8 (or holds a NUL), so
// such bytes never reach the handlers: Postgres refuses them in a text parameter, and a lookup by
// a slug of the path would fail with a 500.
func ValidUTF8(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		valid := func(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }
		ok := valid(r.URL.Path)
		if query, err := url.QueryUnescape(r.URL.RawQuery); ok && err == nil {
			ok = valid(query)
		}
		if !ok {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Recover answers 500 instead of dropping the connection when a handler panics.
func Recover(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if v := recover(); v != nil {
					if v == http.ErrAbortHandler {
						panic(v)
					}
					log.Error("panic", "method", r.Method, "path", r.URL.Path, "panic", v)
					http.Error(w, "Internal Server Error", http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// Serve runs the server on addr until ctx is cancelled, then shuts it down gracefully
// (15 s for running requests). Timeouts protect from slow clients.
//
// With NODE_URL set (deploy's go.transport "node") the service listens on nothing: it serves h
// as a node of the balancer over its own connection (package nodex) and drains when ctx is
// cancelled.
func Serve(ctx context.Context, addr string, h http.Handler, log *slog.Logger) error {
	if opts, ok, err := nodex.FromEnv(log); err != nil {
		return err
	} else if ok {
		log.Info("serving as a node of the balancer", "url", opts.URL, "instance", opts.Instance)
		return nodex.Serve(ctx, h, opts)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", addr)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// LocalPath returns next when it is a path of this site (safe to redirect to after a sign-in:
// no open redirect), def otherwise.
func LocalPath(next, def string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return def
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f {
			return def
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return def
	}
	return next
}

// ClientIP is the client's address: the shared proxy of the deploy module replaces
// X-Forwarded-For with it; RemoteAddr when there is no proxy.
func ClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); ip != "" {
		return ip
	}
	return r.RemoteAddr
}

// IsHTMX: the request comes from htmx.
func IsHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }
