package busx

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"
	"regexp"
	"time"
)

// Browser subscriptions: pages subscribe to the project's channels through the balancer itself
// (deploy.json bus.browser: wss://<the site><path>, default /_bus, same origin as the pages). The
// balancer allows a channel of the route's public patterns at once and asks the project's backend
// about the others (bus.browser.auth): AuthHandler answers there. Services publish as before
// (Client.Publish); every browser subscribed to the channel gets the message.

// channelName is the balancer's rule for channel names: dot-separated segments of lowercase
// letters, digits, "_" and "-", at most 200 bytes.
var channelName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// ValidChannel reports whether name is a channel name the balancer accepts.
func ValidChannel(name string) bool {
	return len(name) <= 200 && channelName.MatchString(name)
}

// AuthHandler answers the balancer's check of a browser's subscription: GET <path>?channel=<name>
// with the browser's Cookie, Authorization, User-Agent, Accept-Language, the client's address in
// X-Forwarded-For / X-Real-IP and X-Bus-Auth: 1. It answers 204 when allow says yes, 403 when no,
// 400 for a missing or invalid name, 405 for any method but GET. The balancer refuses
// the subscription on 401/403/404 and retries later on anything else.
//
// allow reads the request's session (the project's own middleware may run first) and decides
// whether that user may see the channel. It must not have side effects: it is called for every
// subscribe, again after every reconnect, never cached. Mount it on the route's auth path:
//
//	// deploy.json: "bus": {"enabled": true, "browser": {"public": ["main_page"], "auth": "/api/bus/auth"}}
//	mux.Handle("/api/bus/auth", busx.AuthHandler(func(r *http.Request, channel string) bool {
//		user := userFrom(r.Context()) // nil when signed out
//		id, ok := strings.CutPrefix(channel, "money.accounts.")
//		return ok && user != nil && store.OwnsAccount(r.Context(), user.ID, id)
//	}))
//
// Channel names are full (with the project's namespace) and never secret: allow is the only guard.
func AuthHandler(allow func(r *http.Request, channel string) bool) http.Handler {
	return AuthCheckHandler(func(r *http.Request, channel string) (bool, error) { return allow(r, channel), nil })
}

// AuthCheckHandler is AuthHandler for a check that can fail (its database): an error answers 503,
// which the balancer reports to the browser as "unavailable" (retried later), not as "forbidden"
// (final). The error is not shown; log it in check.
func AuthCheckHandler(check func(r *http.Request, channel string) (bool, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		channel := r.URL.Query().Get("channel")
		if !ValidChannel(channel) {
			http.Error(w, "invalid channel", http.StatusBadRequest)
			return
		}
		allowed, err := check(r, channel)
		switch {
		case err != nil:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case !allowed:
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

//go:embed bus.js
var browserJS []byte

// BrowserJS is the browser client, the script of BrowserScript (window.GreyBus).
var BrowserJS = browserJS

// BrowserScript serves the browser client bus.js (no dependencies, a plain script tag: no inline
// code, fits a same-origin script CSP), revalidated by its ETag like httpx's static scripts:
//
//	mux.Handle("GET /static/bus.js", busx.BrowserScript)
//	<script src="/static/bus.js" defer></script>
//
//	const bus = new GreyBus('/_bus')   // a path on the page's host, or a ws(s):// URL
//	const sub = bus.subscribe('money.accounts.42', data => reload(), {onError: (code, message) => …})
//	bus.onConnect(() => resync())      // after every (re)connect, once the subscriptions are answered
//	sub.unsubscribe(); bus.close()
var BrowserScript http.Handler = staticJS("bus.js", browserJS)

func staticJS(name string, data []byte) http.Handler {
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", etag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	})
}
