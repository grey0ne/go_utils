package sentryx

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
)

type pgError struct{}

func (pgError) Error() string { return "relation does not exist" }

func capture(t *testing.T) (*slog.Logger, *sentry.MockTransport, *bytes.Buffer) {
	t.Helper()
	transport := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{Dsn: "https://key@o1.ingest.sentry.io/1", Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	hub := sentry.NewHub(client, sentry.NewScope())
	var out bytes.Buffer
	h := NewHandler(slog.NewJSONHandler(&out, nil))
	h.hub = func() *sentry.Hub { return hub }
	return slog.New(h), transport, &out
}

func logInternal(log *slog.Logger, err error) {
	log.Error("internal error", "path", "/accounts", "err", err)
}

func TestErrorsReported(t *testing.T) {
	log, transport, out := capture(t)
	log.Info("listening", "addr", ":8000")
	log.Warn("slow")
	logInternal(log.With("component", "web").WithGroup("req"), fmt.Errorf("load accounts: %w", pgError{}))

	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Fatalf("every record is logged: %d lines\n%s", n, out)
	}
	events := transport.Events()
	if len(events) != 1 {
		t.Fatalf("only errors go to Sentry: %d events", len(events))
	}
	e := events[0]
	ex := e.Exception[0]
	if ex.Type != "internal error" || ex.Value != "load accounts: relation does not exist" {
		t.Errorf("exception %q: %q", ex.Type, ex.Value)
	}
	if e.Tags["error.type"] != "sentryx.pgError" {
		t.Errorf("error.type %q", e.Tags["error.type"])
	}
	fields := e.Contexts["log"]
	if fields["component"] != "web" || fields["req.path"] != "/accounts" {
		t.Errorf("attributes %v", fields)
	}
	frames := ex.Stacktrace.Frames
	if last := frames[len(frames)-1]; last.Function != "logInternal" {
		t.Errorf("the stack ends at the log call, not %s.%s", last.Module, last.Function)
	}
}

func TestPanic(t *testing.T) {
	log, transport, _ := capture(t)
	func() {
		defer func() {
			if v := recover(); v != nil {
				log.Error("panic", "method", "GET", "panic", v)
			}
		}()
		var m map[string]int
		m["x"] = 1
	}()
	ex := transport.Events()[0].Exception[0]
	if ex.Type != "panic" || !strings.Contains(ex.Value, "nil map") {
		t.Errorf("exception %q: %q", ex.Type, ex.Value)
	}
}

func TestDisabled(t *testing.T) {
	t.Setenv("SENTRY_DSN", "")
	if on, err := Init(); on || err != nil {
		t.Fatalf("Init without a DSN: %v %v", on, err)
	}
	// Without a client the handler only logs.
	var out bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&out, nil)))
	log.Error("x", "err", errors.New("y"))
	if !strings.Contains(out.String(), `"msg":"x"`) {
		t.Error(out.String())
	}
}
