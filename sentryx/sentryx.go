// Package sentryx reports a Go service's errors to Sentry: app.Main calls Init and wraps its
// logger in Handler, so every record at slog.LevelError (a handler's internal error, a panic
// caught by httpx.Recover, a failed background job, a fatal command error) becomes a Sentry event
// with the stack of the log call, the record's message and attributes. Nothing to call in the
// projects: setting SENTRY_DSN in env.prod is enough.
//
// Settings: SENTRY_DSN (none: disabled), SENTRY_ENVIRONMENT (default "production"), the release
// PROJECT_VERSION (written into env.prod by the deploy module's `pc deployprod`, which also creates
// that release in the Sentry projects SENTRY_PROJECTS).
package sentryx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
)

// FlushTimeout: how long Flush waits for the events still being sent.
const FlushTimeout = 5 * time.Second

// Init configures the Sentry client from the environment; false without SENTRY_DSN.
func Init() (bool, error) {
	dsn := strings.TrimSpace(os.Getenv("SENTRY_DSN"))
	if dsn == "" {
		return false, nil
	}
	environment := os.Getenv("SENTRY_ENVIRONMENT")
	if environment == "" {
		environment = "production"
	}
	err := sentry.Init(sentry.ClientOptions{
		Dsn:         dsn,
		Release:     os.Getenv("PROJECT_VERSION"),
		Environment: environment,
	})
	if err != nil {
		return false, fmt.Errorf("sentry: %w", err)
	}
	return true, nil
}

// Flush waits up to FlushTimeout for the queued events (before the process exits).
func Flush() { sentry.Flush(FlushTimeout) }

// Handler passes every record to the next handler and reports those at slog.LevelError or above.
type Handler struct {
	next   slog.Handler
	attrs  []slog.Attr // collected by WithAttrs, keys already prefixed by their groups
	groups []string
	hub    func() *sentry.Hub
}

// NewHandler wraps next.
func NewHandler(next slog.Handler) *Handler {
	return &Handler{next: next, hub: sentry.CurrentHub}
}

func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.next.Enabled(ctx, l)
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		if hub := h.hub(); hub != nil && hub.Client() != nil {
			hub.CaptureEvent(h.event(r))
		}
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(attrs)
	c.attrs = append(append([]slog.Attr{}, h.attrs...), prefixed(h.groups, attrs)...)
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.next = h.next.WithGroup(name)
	c.groups = append(append([]string{}, h.groups...), name)
	return &c
}

func prefixed(groups []string, attrs []slog.Attr) []slog.Attr {
	if len(groups) == 0 {
		return attrs
	}
	p := strings.Join(groups, ".") + "."
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = slog.Attr{Key: p + a.Key, Value: a.Value}
	}
	return out
}

// event: the record as an exception whose type is the message and whose value is the error (the
// first attribute holding one) or the panic; the stack is the log call's, without this package's
// and the logger's frames, so the issue is grouped by where the error was logged.
func (h *Handler) event(r slog.Record) *sentry.Event {
	attrs := append([]slog.Attr{}, h.attrs...)
	var own []slog.Attr
	r.Attrs(func(a slog.Attr) bool {
		own = append(own, a)
		return true
	})
	attrs = append(attrs, prefixed(h.groups, own)...)

	e := sentry.NewEvent()
	e.Level = sentry.LevelError
	if r.Level > slog.LevelError {
		e.Level = sentry.LevelFatal
	}
	e.Message = r.Message
	e.Timestamp = r.Time
	value := r.Message
	var errType string
	fields := sentry.Context{}
	for _, a := range attrs {
		v := a.Value.Resolve()
		fields[a.Key] = extraValue(v)
		if err, ok := v.Any().(error); ok && v.Kind() == slog.KindAny && errType == "" {
			value, errType = err.Error(), innermostType(err)
		} else if a.Key == "panic" && errType == "" {
			value, errType = fmt.Sprint(v.Any()), "panic"
		}
	}
	if len(fields) > 0 {
		e.Contexts["log"] = fields
	}
	if errType != "" {
		e.Tags["error.type"] = errType
	}
	e.Exception = []sentry.Exception{{
		Type:       r.Message,
		Value:      value,
		Stacktrace: trimmed(sentry.NewStacktrace()),
	}}
	return e
}

func extraValue(v slog.Value) any {
	switch v.Kind() {
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return err.Error()
		}
		return fmt.Sprint(v.Any())
	case slog.KindGroup:
		m := map[string]any{}
		for _, a := range v.Group() {
			m[a.Key] = extraValue(a.Value.Resolve())
		}
		return m
	default:
		return v.String()
	}
}

// innermostType: the type of the error at the end of the Unwrap chain (*pgconn.PgError, not
// *fmt.wrapError).
func innermostType(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return fmt.Sprintf("%T", err)
		}
		err = next
	}
}

const ownModule = "github.com/grey0ne/go_utils/sentryx"

// trimmed drops the newest frames of this package and log/slog, so the stack ends at the log call
// (the frames are ordered oldest first).
func trimmed(st *sentry.Stacktrace) *sentry.Stacktrace {
	if st == nil {
		return nil
	}
	end := len(st.Frames)
	for end > 0 && st.Frames[end-1].Module == ownModule && strings.HasPrefix(st.Frames[end-1].Function, "(*Handler).") {
		end--
	}
	for end > 0 && st.Frames[end-1].Module == "log/slog" {
		end--
	}
	st.Frames = st.Frames[:end]
	return st
}
