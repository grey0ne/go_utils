package busx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
)

func TestValidChannel(t *testing.T) {
	for name, want := range map[string]bool{
		"drawr":                         true,
		"drawr.main_page":               true,
		"drawr.game.ab-c_9":             true,
		"":                              false,
		"Drawr.x":                       false,
		"drawr..x":                      false,
		"drawr.":                        false,
		".drawr":                        false,
		"drawr.game:1":                  false,
		"drawr/x":                       false,
		"drawr.*":                       false,
		"drawr.é":                       false,
		strings.Repeat("a", 200):        true,
		strings.Repeat("a", 201):        false,
		"drawr.x\n":                     false,
		"drawr x":                       false,
		strings.Repeat("ab.", 66) + "x": true,
	} {
		if got := ValidChannel(name); got != want {
			t.Errorf("ValidChannel(%q) = %v", name, got)
		}
	}
}

func TestAuthHandler(t *testing.T) {
	var calls []string
	h := AuthHandler(func(r *http.Request, channel string) bool {
		calls = append(calls, channel)
		return r.Header.Get("Cookie") == "session=ok" && strings.HasPrefix(channel, "money.accounts.")
	})
	for _, c := range []struct {
		method, query, cookie string
		want                  int
	}{
		{"GET", "money.accounts.42", "session=ok", http.StatusNoContent},
		{"GET", "money.accounts.42", "", http.StatusForbidden},
		{"GET", "money.other", "session=ok", http.StatusForbidden},
		{"GET", "", "session=ok", http.StatusBadRequest},
		{"GET", "Money.accounts.42", "session=ok", http.StatusBadRequest},
		{"GET", strings.Repeat("a", 201), "session=ok", http.StatusBadRequest},
		{"POST", "money.accounts.42", "session=ok", http.StatusMethodNotAllowed},
		{"HEAD", "money.accounts.42", "session=ok", http.StatusMethodNotAllowed},
	} {
		calls = nil
		req := httptest.NewRequest(c.method, "/api/bus/auth?channel="+url.QueryEscape(c.query), nil)
		req.Header.Set("X-Bus-Auth", "1")
		if c.cookie != "" {
			req.Header.Set("Cookie", c.cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s %q cookie %q: %d, want %d", c.method, c.query, c.cookie, rec.Code, c.want)
		}
		if called := len(calls) > 0; called != (c.want == http.StatusNoContent || c.want == http.StatusForbidden) {
			t.Errorf("%s %q: allow called %v", c.method, c.query, calls)
		}
	}
	// a repeated parameter: the first value is the channel
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/a?channel=bad..name&channel=money.accounts.1", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("repeated channel: %d", rec.Code)
	}
}

func TestBrowserScript(t *testing.T) {
	rec := httptest.NewRecorder()
	BrowserScript.ServeHTTP(rec, httptest.NewRequest("GET", "/static/bus.js", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || etag == "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(rec.Body.String(), "window.GreyBus") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	req := httptest.NewRequest("GET", "/static/bus.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	BrowserScript.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d", rec.Code)
	}
}

// TestBrowserClient runs the client's own tests (bus_test.mjs) when node is installed.
func TestBrowserClient(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: bus_test.mjs not run")
	}
	out, err := exec.Command(node, "--test", "bus_test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test bus_test.mjs: %v\n%s", err, out)
	}
}

func TestAuthCheckHandlerError(t *testing.T) {
	h := AuthCheckHandler(func(r *http.Request, channel string) (bool, error) {
		if channel == "money.down" {
			return false, errors.New("database down")
		}
		return channel == "money.ok", nil
	})
	for channel, want := range map[string]int{"money.ok": 204, "money.no": 403, "money.down": 503, "Bad": 400} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/bus/auth?channel="+channel, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", channel, rec.Code, want)
		}
	}
}
