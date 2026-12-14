package busx

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testToken = "test-token-0123456789abcdef0123456789"

// fakeBus speaks the balancer's protocol (deploy/proxy/bus.go): fan-out to the other
// subscribers, acks for frames with an id.
type fakeBus struct {
	mu    sync.Mutex
	conns map[*websocket.Conn]map[string]bool
}

func (b *fakeBus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, "unknown bus token", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.conns[conn] = map[string]bool{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.conns, conn)
		b.mu.Unlock()
		conn.CloseNow() //nolint:errcheck
	}()
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var f frame
		_ = json.Unmarshal(data, &f)
		b.mu.Lock()
		switch f.Type {
		case "subscribe":
			b.conns[conn][f.Channel] = true
		case "publish":
			msg, _ := json.Marshal(frame{Type: "message", Channel: f.Channel, Data: f.Data})
			for other, subs := range b.conns {
				if other != conn && subs[f.Channel] {
					_ = other.Write(context.Background(), websocket.MessageText, msg)
				}
			}
		}
		b.mu.Unlock()
		if f.ID != 0 {
			ack, _ := json.Marshal(frame{Type: "ack", ID: f.ID})
			_ = conn.Write(context.Background(), websocket.MessageText, ack)
		}
	}
}

// dropAll closes every connection (the balancer restarts).
func (b *fakeBus) dropAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for conn := range b.conns {
		conn.CloseNow() //nolint:errcheck
	}
}

func (b *fakeBus) subscribers(channel string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, subs := range b.conns {
		if subs[channel] {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func setup(t *testing.T) (*fakeBus, string) {
	bus := &fakeBus{conns: map[*websocket.Conn]map[string]bool{}}
	server := httptest.NewServer(bus)
	t.Cleanup(server.Close)
	return bus, "ws" + strings.TrimPrefix(server.URL, "http")
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestPublishSubscribeReconnect(t *testing.T) {
	bus, url := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub := New(url, testToken, quiet())
	got := make(chan string, 10)
	sub.Subscribe("demo.events", func(data json.RawMessage) { got <- string(data) })
	connects := make(chan struct{}, 10)
	sub.OnConnect(func() { connects <- struct{}{} })
	go sub.Run(ctx)

	pub := New(url, testToken, quiet())
	if err := pub.Publish(ctx, "demo.events", 1); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("publish before Run: %v", err)
	}
	go pub.Run(ctx)
	<-connects
	eventually(t, "subscribed", func() bool { return bus.subscribers("demo.events") == 1 && pub.Connected() })

	if err := pub.Publish(ctx, "demo.events", map[string]int{"id": 42}); err != nil {
		t.Fatal(err)
	}
	if data := <-got; data != `{"id":42}` {
		t.Fatalf("got %s", data)
	}

	// The balancer restarts: both reconnect, the subscription is sent again, OnConnect runs.
	bus.dropAll()
	select {
	case <-connects:
	case <-time.After(5 * time.Second):
		t.Fatal("OnConnect after the reconnect")
	}
	eventually(t, "resubscribed", func() bool { return bus.subscribers("demo.events") == 1 && pub.Connected() })
	if err := pub.Publish(ctx, "demo.events", "again"); err != nil {
		t.Fatal(err)
	}
	if data := <-got; data != `"again"` {
		t.Fatalf("got %s", data)
	}

	// A subscription added while connected is sent at once.
	other := make(chan string, 1)
	sub.Subscribe("demo.other", func(data json.RawMessage) { other <- string(data) })
	eventually(t, "late subscription", func() bool { return bus.subscribers("demo.other") == 1 })
	if err := pub.Publish(ctx, "demo.other", true); err != nil {
		t.Fatal(err)
	}
	if data := <-other; data != "true" {
		t.Fatalf("got %s", data)
	}
}

func TestWrongToken(t *testing.T) {
	_, url := setup(t)
	c := New(url, "wrong-token-0123456789abcdef0123456789", quiet())
	err := c.session(context.Background())
	if err == nil || !strings.Contains(err.Error(), "BUS_TOKEN") {
		t.Fatalf("session: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("NODE_URL", "")
	t.Setenv("BUS_URL", "")
	if c, err := FromEnv(quiet()); c != nil || err != nil {
		t.Fatalf("without BUS_URL: %v %v", c, err)
	}
	t.Setenv("BUS_URL", "ws://proxy:7070/bus")
	t.Setenv("BUS_TOKEN", "")
	if _, err := FromEnv(quiet()); err == nil {
		t.Fatal("BUS_URL without BUS_TOKEN accepted")
	}
	t.Setenv("BUS_TOKEN", testToken)
	if c, err := FromEnv(quiet()); c == nil || err != nil {
		t.Fatalf("configured: %v", err)
	}
}

func TestFromEnvNode(t *testing.T) {
	t.Setenv("NODE_URL", "http://proxy:7070/node")
	t.Setenv("BUS_URL", "ws://proxy:7070/bus")
	if c, err := FromEnv(quiet()); err != nil || c == nil || !c.node {
		t.Fatalf("with NODE_URL: %+v %v", c, err)
	}
}

// A bus stream of the node connection: subscriptions first, then the callbacks; messages in,
// publishes out, one JSON frame per line; the client is disconnected when the stream ends.
func TestNodeStream(t *testing.T) {
	c := NewNode(quiet())
	got := make(chan string, 1)
	c.Subscribe("demo.a", func(data json.RawMessage) { got <- string(data) })
	connected := make(chan struct{}, 1)
	c.OnConnect(func() { connected <- struct{}{} })
	in, toClient := io.Pipe()
	fromClient, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- c.stream(context.Background(), in, out) }()
	lines := bufio.NewReader(fromClient)
	if line, _ := lines.ReadString('\n'); !strings.Contains(line, `"type":"subscribe"`) || !strings.Contains(line, `"channel":"demo.a"`) {
		t.Fatalf("subscribe: %q", line)
	}
	<-connected
	io.WriteString(toClient, `{"type":"message","channel":"demo.a","data":{"n":1}}`+"\n") //nolint:errcheck
	if data := <-got; data != `{"n":1}` {
		t.Fatalf("message: %s", data)
	}
	go c.Publish(context.Background(), "demo.b", map[string]int{"n": 2}) //nolint:errcheck
	if line, _ := lines.ReadString('\n'); line != `{"type":"publish","channel":"demo.b","data":{"n":2}}`+"\n" {
		t.Fatalf("publish: %q", line)
	}
	toClient.Close()
	if err := <-done; !errors.Is(err, io.EOF) {
		t.Fatalf("stream: %v", err)
	}
	if c.Connected() || !errors.Is(c.Publish(context.Background(), "demo.b", 1), ErrNotConnected) {
		t.Fatal("still connected after the stream ended")
	}
}
