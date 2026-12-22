package nodex

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// hubEvent: a callback of the hub under test.
type hubEvent struct {
	kind    string // ready, connected, disconnected, key, unkey
	session string
	current bool
	key     string
}

type testHub struct {
	hub     *Hub[string]
	ts      *httptest.Server
	tlsConf *tls.Config
	events  chan hubEvent
	mu      sync.Mutex
	readyFn func(p *Peer[string]) error
}

// newTestHub: a Hub on a TLS listener, as a service's connect path behind its HTTPS listener;
// the token "good-<name>" is the node <name>, "disabled" is refused with 403, "broken" fails.
func newTestHub(t *testing.T, opts HubOptions[string]) *testHub {
	th := &testHub{events: make(chan hubEvent, 100)}
	opts.Authenticate = func(r *http.Request, token string) (string, string, error) {
		switch {
		case strings.HasPrefix(token, "good-"):
			name := strings.TrimPrefix(token, "good-")
			return "id-" + name, name, nil
		case token == "disabled":
			return "", "", Refuse(http.StatusForbidden, "node disabled")
		case token == "broken":
			return "", "", errors.New("database down")
		}
		return "", "", Refuse(http.StatusUnauthorized, "unknown node token")
	}
	opts.Ready = func(ctx context.Context, p *Peer[string]) error {
		// The node is asked before it is registered (its status, its version).
		resp, err := p.Client().Get("http://node/who")
		if err != nil {
			return err
		}
		resp.Body.Close()
		th.events <- hubEvent{kind: "ready", session: p.Session()}
		th.mu.Lock()
		fn := th.readyFn
		th.mu.Unlock()
		if fn != nil {
			return fn(p)
		}
		return nil
	}
	opts.Connected = func(p *Peer[string]) { th.events <- hubEvent{kind: "connected", session: p.Session()} }
	opts.Disconnected = func(p *Peer[string], current bool) {
		th.events <- hubEvent{kind: "disconnected", session: p.Session(), current: current}
	}
	opts.Key = func(p *Peer[string], key string, held bool) {
		kind := "key"
		if !held {
			kind = "unkey"
		}
		th.events <- hubEvent{kind: kind, session: p.Session(), key: key}
	}
	opts.Log = quiet()
	th.hub = NewHub(opts)
	mux := http.NewServeMux()
	mux.Handle("/node/connect", th.hub)
	th.ts = httptest.NewUnstartedServer(mux)
	th.ts.EnableHTTP2 = true // the node still speaks HTTP/1.1 for the upgrade (ALPN http/1.1)
	th.ts.StartTLS()
	pool := x509.NewCertPool()
	pool.AddCert(th.ts.Certificate())
	th.tlsConf = &tls.Config{RootCAs: pool}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		th.hub.Shutdown(ctx)
		th.ts.Close()
	})
	return th
}

// http1: a client of the hub speaking HTTP/1.1 (an upgrade is an HTTP/1.1 request).
func (th *testHub) http1() *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: th.tlsConf}}
}

func (th *testHub) url() string { return th.ts.URL + "/node/connect" }

// node: Serve against the hub with the token, until the returned cancel.
func (th *testHub) node(t *testing.T, token string) (context.CancelFunc, chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, app(), Options{URL: th.url(), Token: token, Instance: "mac", TLSConfig: th.tlsConf, Drain: 2 * time.Second, Log: quiet()})
	}()
	t.Cleanup(cancel)
	return cancel, done
}

func (th *testHub) expect(t *testing.T, kind string) hubEvent {
	t.Helper()
	select {
	case e := <-th.events:
		if e.kind != kind {
			t.Fatalf("event %+v, want %s", e, kind)
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s event", kind)
		return hubEvent{}
	}
}

func hubGet(t *testing.T, c *http.Client, url string) (string, error) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

// A node (Serve) connects to a Hub over TLS; the hub sends it requests over HTTP/2, sees its
// keys and its end.
func TestHub(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	if _, err := hubGet(t, th.hub.Client("id-mac"), "http://node/who"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("before connecting: %v", err)
	}
	if err := Announce("hubtest.held.1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Withdraw("hubtest.held.1"); Withdraw("hubtest.held.2") })
	cancel, done := th.node(t, "good-mac")
	ready := th.expect(t, "ready")
	conn := th.expect(t, "connected")
	if ready.session != conn.session || conn.session == "" {
		t.Fatalf("sessions %q %q", ready.session, conn.session)
	}
	if e := th.expect(t, "key"); e.key != "hubtest.held.1" {
		t.Fatalf("key %+v", e)
	}
	p := th.hub.Peer("id-mac")
	if p == nil || p.Node() != "mac" || p.Instance() != "mac" || p.Session() != conn.session {
		t.Fatalf("peer %+v", p)
	}
	if peers := th.hub.Peers(); len(peers) != 1 || peers[0] != p {
		t.Fatalf("peers %v", peers)
	}
	body, err := hubGet(t, th.hub.Client("id-mac"), "http://anything/who")
	if err != nil || !strings.HasPrefix(body, "HTTP/2.0 node") {
		t.Fatalf("who: %q %v", body, err)
	}
	if err := Announce("hubtest.held.2"); err != nil {
		t.Fatal(err)
	}
	if e := th.expect(t, "key"); e.key != "hubtest.held.2" {
		t.Fatalf("key %+v", e)
	}
	Withdraw("hubtest.held.1")
	if e := th.expect(t, "unkey"); e.key != "hubtest.held.1" {
		t.Fatalf("unkey %+v", e)
	}
	if keys := p.Keys(); len(keys) != 1 || keys[0] != "hubtest.held.2" {
		t.Fatalf("keys %v", keys)
	}
	if p.InFlight() != 0 {
		t.Fatalf("in flight %d", p.InFlight())
	}

	// The node stops: "draining", the hub closes the idle connection, Serve returns at once.
	start := time.Now()
	cancel()
	if e := th.expect(t, "unkey"); e.key != "hubtest.held.2" {
		t.Fatalf("unkey at the end %+v", e)
	}
	if e := th.expect(t, "disconnected"); !e.current {
		t.Fatalf("disconnected %+v", e)
	}
	select {
	case <-done:
		if d := time.Since(start); d > time.Second {
			t.Fatalf("drained in %s: the hub did not close the connection", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return")
	}
	if th.hub.Peer("id-mac") != nil {
		t.Fatal("still registered")
	}
	if _, err := p.RoundTrip(httptest.NewRequest("GET", "http://node/who", nil)); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("after the end: %v", err)
	}
}

// The upgrade's refusals: answered to the node, which keeps retrying.
func TestHubRefusals(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	client := th.http1()
	upgrade := func(method, token, proto string) (int, string) {
		req, _ := http.NewRequest(method, th.url(), nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if proto != "" {
			req.Header.Set("Upgrade", proto)
			req.Header.Set("Connection", "Upgrade")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(body))
	}
	for _, c := range []struct {
		method, token, proto string
		status               int
		body                 string
	}{
		{"GET", "", protocol, 401, "unknown node token"},
		{"GET", "nope", protocol, 401, "unknown node token"},
		{"GET", "disabled", protocol, 403, "node disabled"},
		{"GET", "broken", protocol, 503, "try again later"},
		{"GET", "good-mac", "", 400, "Upgrade: grey-node/1 expected (go_utils nodex)"},
		{"POST", "good-mac", protocol, 405, "GET with Upgrade: grey-node/1 expected"},
	} {
		if status, body := upgrade(c.method, c.token, c.proto); status != c.status || body != c.body {
			t.Errorf("%s %q %q: %d %q, want %d %q", c.method, c.token, c.proto, status, body, c.status, c.body)
		}
	}
	// A refused node retries; never registered.
	th.node(t, "disabled")
	time.Sleep(300 * time.Millisecond)
	if len(th.hub.Peers()) != 0 {
		t.Fatal("a refused node registered")
	}
	select {
	case e := <-th.events:
		t.Fatalf("event %+v", e)
	default:
	}
}

// Ready refusing a node closes it (it reconnects); a node not ready in time is closed.
func TestHubReadyRefused(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	th.mu.Lock()
	th.readyFn = func(*Peer[string]) error { return errors.New("protocol version 1 is not supported") }
	th.mu.Unlock()
	th.node(t, "good-mac")
	first := th.expect(t, "ready")
	second := th.expect(t, "ready") // reconnected
	if first.session == second.session {
		t.Fatal("the same connection twice")
	}
	if th.hub.Peer("id-mac") != nil {
		t.Fatal("registered")
	}
	th.mu.Lock()
	th.readyFn = nil
	th.mu.Unlock()
	for e := th.expect(t, "ready"); ; e = <-th.events {
		if e.kind == "connected" {
			break
		}
	}

	// Ready taking longer than ReadyTimeout: closed.
	slow := newTestHub(t, HubOptions[string]{ReadyTimeout: 200 * time.Millisecond})
	slow.readyFn = func(p *Peer[string]) error {
		<-p.Context().Done()
		return p.Context().Err()
	}
	slow.node(t, "good-slow")
	slow.expect(t, "ready")
	slow.expect(t, "ready") // closed, reconnected
	if slow.hub.Peer("id-slow") != nil {
		t.Fatal("registered")
	}
}

// A reconnect of the same node replaces its connection (the old one closed, not current); a
// connection closed by the hub (Close) makes the node reconnect.
func TestHubReplaceAndReconnect(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	cancel1, _ := th.node(t, "good-mac")
	th.expect(t, "ready")
	first := th.expect(t, "connected")
	cancel2, _ := th.node(t, "good-mac") // the same node from elsewhere (or after a lost connection)
	th.expect(t, "ready")
	// The new connection registered, the old one ended (in either order).
	var second, replaced hubEvent
	for range 2 {
		select {
		case e := <-th.events:
			switch e.kind {
			case "connected":
				second = e
			case "disconnected":
				replaced = e
			default:
				t.Fatalf("event %+v", e)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
		}
	}
	if replaced.session != first.session || replaced.current || second.session == "" {
		t.Fatalf("replaced: %+v, then %+v", replaced, second)
	}
	if p := th.hub.Peer("id-mac"); p == nil || p.Session() != second.session {
		t.Fatal("the new connection is not the node's")
	}
	cancel1()
	cancel2()
	if e := th.expect(t, "disconnected"); e.session != second.session || !e.current {
		t.Fatalf("ended: %+v", e)
	}

	// The hub closes the connection (the node was disabled meanwhile): the node reconnects.
	th.node(t, "good-other")
	th.expect(t, "ready")
	c := th.expect(t, "connected")
	th.hub.Peer("id-other").Close()
	if e := th.expect(t, "disconnected"); e.session != c.session || !e.current {
		t.Fatalf("closed: %+v", e)
	}
	th.expect(t, "ready")
	if e := th.expect(t, "connected"); e.session == c.session {
		t.Fatal("not a new connection")
	}
	body, err := hubGet(t, th.hub.Client("id-other"), "http://node/who")
	if err != nil || !strings.HasPrefix(body, "HTTP/2.0") {
		t.Fatalf("after the reconnect: %q %v", body, err)
	}
}

// A draining node gets no new requests; its request in flight completes, then the hub closes it.
func TestHubNodeDrains(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	cancel, done := th.node(t, "good-mac")
	th.expect(t, "ready")
	th.expect(t, "connected")
	p := th.hub.Peer("id-mac")
	slow := make(chan string, 1)
	go func() {
		body, err := hubGet(t, p.Client(), "http://node/slow")
		if err != nil {
			body = err.Error()
		}
		slow <- body
	}()
	for p.InFlight() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	for !p.Draining() {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := hubGet(t, p.Client(), "http://node/who"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("a request to a draining node: %v", err)
	}
	if got := <-slow; got != "done" {
		t.Fatalf("in flight: %q", got)
	}
	th.expect(t, "disconnected")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Serve did not return once the hub closed")
	}
}

// Shutdown: requests in flight complete, the connections close, new nodes are refused.
func TestHubShutdown(t *testing.T) {
	th := newTestHub(t, HubOptions[string]{})
	th.node(t, "good-mac")
	th.expect(t, "ready")
	th.expect(t, "connected")
	p := th.hub.Peer("id-mac")
	slow := make(chan string, 1)
	go func() {
		body, err := hubGet(t, p.Client(), "http://node/slow")
		if err != nil {
			body = err.Error()
		}
		slow <- body
	}()
	for p.InFlight() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	th.hub.Shutdown(ctx)
	if got := <-slow; got != "done" {
		t.Fatalf("in flight: %q", got)
	}
	select {
	case <-p.Done():
	default:
		t.Fatal("not closed")
	}
	th.expect(t, "disconnected")
	req, _ := http.NewRequest("GET", th.url(), nil)
	req.Header.Set("Authorization", "Bearer good-mac")
	req.Header.Set("Upgrade", protocol)
	resp, err := th.http1().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("after Shutdown: %d", resp.StatusCode)
	}
}
