package nodex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// serveOn serves app() as a node of several balancers (the first is the instance's own).
func serveOn(t *testing.T, readyFile string, readyWait time.Duration, balancers ...*fakeBalancer) (context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var rest []string
	for _, b := range balancers[1:] {
		rest = append(rest, b.url())
	}
	go func() {
		done <- Serve(ctx, app(), Options{URL: balancers[0].url(), URLs: rest, Token: testToken, Instance: "test-1",
			Drain: time.Second, ReadyFile: readyFile, ReadyWait: readyWait, Log: quiet()})
	}()
	t.Cleanup(cancel)
	return cancel, done
}

func get(t *testing.T, n *fakeNode, path string) string {
	t.Helper()
	resp, err := n.client.Get("http://node" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// Every balancer gets a connection serving the handler; the node drains from all of them.
func TestSeveralBalancers(t *testing.T) {
	own, other := newFakeBalancer(t), newFakeBalancer(t)
	ready := filepath.Join(t.TempDir(), "ready")
	other.refuse.Store(true) // the other server's balancer is not reachable yet
	cancel, done := serveOn(t, ready, time.Minute, own, other)
	a := own.next(t)
	if got := get(t, a, "/who"); !strings.HasPrefix(got, "HTTP/2.0") {
		t.Fatalf("own balancer: %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	if exists(ready) {
		t.Fatal("ready before every balancer heard it")
	}
	other.refuse.Store(false)
	b := other.next(t)
	if got := get(t, b, "/who"); !strings.HasPrefix(got, "HTTP/2.0") {
		t.Fatalf("other balancer: %q", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !exists(ready) {
		if time.Now().After(deadline) {
			t.Fatal("no ready file once every balancer heard it")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	a.expectLine(t, "draining")
	b.expectLine(t, "draining")
	a.conn.Close()
	select {
	case <-done:
		t.Fatal("Serve returned while a balancer still had the node")
	case <-time.After(100 * time.Millisecond):
	}
	b.conn.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after every balancer closed")
	}
}

// A balancer of another server that stays unreachable delays the ready file by ReadyWait only.
func TestReadyWait(t *testing.T) {
	own, other := newFakeBalancer(t), newFakeBalancer(t)
	other.refuse.Store(true)
	ready := filepath.Join(t.TempDir(), "ready")
	serveOn(t, ready, 150*time.Millisecond, own, other)
	own.next(t)
	deadline := time.Now().Add(2 * time.Second)
	for !exists(ready) {
		if time.Now().After(deadline) {
			t.Fatal("no ready file after ReadyWait")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The bus rides the connection of the instance's own balancer only.
func TestBusOnOwnBalancerOnly(t *testing.T) {
	stop := HandleBus(func(ctx context.Context, in io.Reader, out io.Writer) error { <-ctx.Done(); return nil })
	t.Cleanup(stop)
	own, other := newFakeBalancer(t), newFakeBalancer(t)
	serveOn(t, "", 0, own, other)
	a, b := own.next(t), other.next(t)
	a.expectLine(t, "bus")
	b.expectNoLine(t)
}

func TestKeys(t *testing.T) {
	t.Cleanup(func() {
		Withdraw("app.machine.1")
		Withdraw("app.machine.2")
	})
	if err := Announce("app.machine.1"); err != nil {
		t.Fatal(err)
	}
	if err := Announce("Bad Key"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
	own, other := newFakeBalancer(t), newFakeBalancer(t)
	cancel, _ := serveOn(t, "", 0, own, other)
	a, b := own.next(t), other.next(t)
	// Held before the connection: sent after "ready"; later changes on every connection.
	a.expectLine(t, "key app.machine.1")
	b.expectLine(t, "key app.machine.1")
	if err := Announce("app.machine.2"); err != nil {
		t.Fatal(err)
	}
	if err := Announce("app.machine.2"); err != nil { // held: not sent again
		t.Fatal(err)
	}
	a.expectLine(t, "key app.machine.2")
	b.expectLine(t, "key app.machine.2")
	Withdraw("app.machine.1")
	Withdraw("app.machine.1")
	a.expectLine(t, "unkey app.machine.1")
	b.expectLine(t, "unkey app.machine.1")
	a.expectNoLine(t)

	// A reconnect announces what is held now.
	b.conn.Close()
	b = other.next(t)
	b.expectLine(t, "key app.machine.2")
	b.expectNoLine(t)

	// Draining: no more keys (the balancer drops the node's keys itself).
	cancel()
	a.expectLine(t, "draining")
	Withdraw("app.machine.2")
	a.expectNoLine(t)
}

func TestForwarder(t *testing.T) {
	var got *http.Request
	var body string
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		if r.Header.Get(keyHeader) == "app.gone" {
			w.Header().Set(forwardErrorHeader, forwardErrorNoKey)
			http.Error(w, "no node holds the key", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/_node/forward/busy" {
			http.Error(w, "the holder's own 503", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok") //nolint:errcheck
	}))
	t.Cleanup(internal.Close)
	f, err := NewForwarder(Options{URL: internal.URL + "/node", Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: f.Transport("app.machine.7")}
	req, _ := http.NewRequest(http.MethodPost, "http://ignored.example/internal/nodes/7/run?a=1&b=%2F", strings.NewReader("payload"))
	req.Header.Set("Authorization", "Bearer the-service-own") // replaced: the token goes to the balancer
	req.Header.Set("X-Internal-Token", "kept")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Method != http.MethodPost || got.URL.Path != "/_node/forward/internal/nodes/7/run" || got.URL.RawQuery != "a=1&b=%2F" ||
		got.Header.Get(keyHeader) != "app.machine.7" || got.Header.Get("Authorization") != "Bearer "+testToken ||
		got.Header.Get("X-Internal-Token") != "kept" || body != "payload" {
		t.Fatalf("forwarded: %s %s ? %s %v body %q", got.Method, got.URL.Path, got.URL.RawQuery, got.Header, body)
	}

	req, _ = http.NewRequest(http.MethodGet, "/x", nil)
	if _, err := f.Do(req, "app.gone"); !errors.Is(err, ErrNoHolder) {
		t.Fatalf("no holder: %v", err)
	}
	req, _ = http.NewRequest(http.MethodGet, "/busy", nil)
	if resp, err := f.Do(req, "app.machine.7"); err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the holder's 503: %v", err)
	} else {
		resp.Body.Close()
	}
	if _, err := f.Do(req, "Bad"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
	if _, err := NewForwarder(Options{URL: "https://ci.example.com/_grey/node", Token: testToken}); err == nil {
		t.Fatal("a remote node's forwarder accepted")
	}
}

func TestFromEnvSeveral(t *testing.T) {
	t.Setenv("NODE_URL", "http://proxy:7070/node  https://ams2.example.com/_grey/node")
	t.Setenv("NODE_TOKEN", testToken)
	opts, ok, err := FromEnv(quiet())
	if !ok || err != nil || opts.URL != "http://proxy:7070/node" || len(opts.URLs) != 1 || opts.URLs[0] != "https://ams2.example.com/_grey/node" {
		t.Fatalf("%+v %v %v", opts, ok, err)
	}
	if f, ok, err := ForwarderFromEnv(); !ok || err != nil || f.base != "http://proxy:7070/_node/forward" {
		t.Fatalf("forwarder: %+v %v %v", f, ok, err)
	}
	if err := Serve(context.Background(), app(), Options{URL: "http://proxy:7070/node", URLs: []string{"proxy"}}); err == nil {
		t.Fatal("a bad second URL accepted")
	}
}
