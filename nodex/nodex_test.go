package nodex

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "node-token-0123456789abcdef0123456789"

// fakeBalancer speaks the balancer's side of the protocol: it accepts nodes, opens the control
// stream and sends requests over HTTP/2 (the standard library's client over the node's conn).
type fakeBalancer struct {
	ln net.Listener
	// scheme of url(): http, or https for a balancer with newTLSBalancer.
	scheme  string
	host    string
	tlsConf *tls.Config
	accepts atomic.Int64
	nodes   chan *fakeNode
	refuse  atomic.Bool
}

type fakeNode struct {
	conn     net.Conn
	client   *http.Client
	control  *bufio.Reader
	instance string
	pumpOnce sync.Once
	lines    chan string
}

// controlLines: the control stream's lines after "ready", read in the background (a read with
// a timeout must not lose the line it was waiting for).
func (n *fakeNode) controlLines() chan string {
	n.pumpOnce.Do(func() {
		n.lines = make(chan string, 64)
		go func() {
			defer close(n.lines)
			for {
				line, err := n.control.ReadString('\n')
				if err != nil {
					return
				}
				n.lines <- strings.TrimSuffix(line, "\n")
			}
		}()
	})
	return n.lines
}

// expectLine: the next control line within a second.
func (n *fakeNode) expectLine(t *testing.T, want string) {
	t.Helper()
	select {
	case line := <-n.controlLines():
		if line != want {
			t.Fatalf("control line %q, want %q", line, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("no control line, want %q", want)
	}
}

// expectNoLine: no control line for a while.
func (n *fakeNode) expectNoLine(t *testing.T) {
	t.Helper()
	select {
	case line := <-n.controlLines():
		t.Fatalf("unexpected control line %q", line)
	case <-time.After(100 * time.Millisecond):
	}
}

func newFakeBalancer(t *testing.T) *fakeBalancer {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBalancer{ln: ln, scheme: "http", nodes: make(chan *fakeNode, 10)}
	t.Cleanup(func() { ln.Close() })
	go b.accept(t)
	return b
}

// newTLSBalancer: a balancer on TLS, like the public HTTPS listener a remote node dials; its
// certificate is httptest's (example.com, 127.0.0.1), trusted by tlsConf.
func newTLSBalancer(t *testing.T) *fakeBalancer {
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	certs, pool := ts.TLS.Certificates, x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	ts.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln = tls.NewListener(ln, &tls.Config{Certificates: certs, NextProtos: []string{"http/1.1"}})
	b := &fakeBalancer{ln: ln, scheme: "https", host: "example.com", tlsConf: &tls.Config{RootCAs: pool}, nodes: make(chan *fakeNode, 10)}
	t.Cleanup(func() { ln.Close() })
	go b.accept(t)
	return b
}

func port(a net.Addr) string { _, p, _ := net.SplitHostPort(a.String()); return p }

func (b *fakeBalancer) url() string { return b.scheme + "://" + b.ln.Addr().String() + "/node" }

func (b *fakeBalancer) accept(t *testing.T) {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.accepts.Add(1)
		go func() {
			br := bufio.NewReader(conn)
			req, err := http.ReadRequest(br)
			if err != nil || req.URL.Path != "/node" || req.Header.Get("Upgrade") != protocol || (b.host != "" && req.Host != b.host+":"+port(b.ln.Addr())) {
				conn.Close()
				return
			}
			if b.refuse.Load() || req.Header.Get("Authorization") != "Bearer "+testToken {
				io.WriteString(conn, "HTTP/1.1 401 Unauthorized\r\nContent-Length: 17\r\n\r\nunknown bus token") //nolint:errcheck
				conn.Close()
				return
			}
			io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: grey-node/1\r\nConnection: Upgrade\r\n\r\n") //nolint:errcheck
			used := atomic.Bool{}
			transport := &http.Transport{
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					if used.Swap(true) {
						return nil, net.ErrClosed
					}
					return conn, nil
				},
			}
			transport.Protocols = new(http.Protocols)
			transport.Protocols.SetUnencryptedHTTP2(true)
			client := &http.Client{Transport: transport}
			resp, err := client.Get("http://node" + controlPath)
			if err != nil {
				conn.Close()
				return
			}
			b.nodes <- &fakeNode{conn: conn, client: client, control: bufio.NewReader(resp.Body), instance: req.Header.Get("X-Node-Instance")}
		}()
	}
}

func (b *fakeBalancer) next(t *testing.T) *fakeNode {
	t.Helper()
	select {
	case n := <-b.nodes:
		if line, err := n.control.ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("control: %q %v", line, err)
		}
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("no node connected")
		return nil
	}
}

func app() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /who", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s", r.Proto, r.Host, r.Header.Get("X-Real-IP"))
	})
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, "done") //nolint:errcheck
	})
	// A handler that hijacks, like a WebSocket library: works through the tunnel.
	mux.HandleFunc("GET /raw", func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n") //nolint:errcheck
		buf.Flush()                                                                                         //nolint:errcheck
		line, _ := buf.ReadString('\n')
		buf.WriteString("echo: " + line) //nolint:errcheck
		buf.Flush()                      //nolint:errcheck
	})
	return mux
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func serve(t *testing.T, b *fakeBalancer) (context.CancelFunc, chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, app(), Options{URL: b.url(), Token: testToken, Instance: "test-1", Drain: time.Second, Log: quiet()})
	}()
	t.Cleanup(cancel)
	return cancel, done
}

// TestRemote: a node outside the server's network dials the balancer's public listener over TLS
// (the certificate checked against the URL's host, or TLSConfig.ServerName).
func TestRemote(t *testing.T) {
	b := newTLSBalancer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tlsConf := b.tlsConf.Clone()
	tlsConf.ServerName = b.host
	go Serve(ctx, app(), Options{URL: b.url(), Token: testToken, Instance: "mac", TLSConfig: tlsConf, Log: quiet()}) //nolint:errcheck
	n := b.next(t)
	if n.instance != "mac" {
		t.Fatalf("instance %q", n.instance)
	}
	resp, err := n.client.Get("http://node/who")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasPrefix(string(body), "HTTP/2.0") {
		t.Fatalf("who: %s", body)
	}
	// An untrusted certificate: never connects.
	bad := newTLSBalancer(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	go Serve(ctx2, app(), Options{URL: bad.url(), Token: testToken, Log: quiet()}) //nolint:errcheck
	time.Sleep(300 * time.Millisecond)
	if bad.accepts.Load() == 0 {
		t.Fatal("no TLS attempt")
	}
	select {
	case <-bad.nodes:
		t.Fatal("a node connected over an untrusted certificate")
	default:
	}
	if err := Serve(context.Background(), app(), Options{URL: "ftp://x/node"}); err == nil {
		t.Fatal("ftp accepted")
	}
}

func TestRequests(t *testing.T) {
	b := newFakeBalancer(t)
	ready := t.TempDir() + "/ready"
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go Serve(ctx, app(), Options{URL: b.url(), Token: testToken, Instance: "test-1", ReadyFile: ready, Log: quiet()}) //nolint:errcheck
	n := b.next(t)
	deadline := time.Now().Add(2 * time.Second)
	for _, err := os.Stat(ready); err != nil; _, err = os.Stat(ready) {
		if time.Now().After(deadline) {
			t.Fatal("no ready file")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n.instance != "test-1" {
		t.Fatalf("instance %q", n.instance)
	}
	req, _ := http.NewRequest("GET", "http://node/who", nil)
	req.Host = "mail.example.com"
	req.Header.Set("X-Real-IP", "203.0.113.7")
	resp, err := n.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "HTTP/2.0 mail.example.com 203.0.113.7" {
		t.Fatalf("who: %q", body)
	}

}

// The tunnel's node side: a CONNECT stream's body is a raw HTTP/1.1 connection served by the
// service's handler, which may hijack it. (The standard library's HTTP/2 client does not return
// CONNECT responses, so this calls the stream handler directly; through the real balancer, whose
// client is x/net's, the tunnel is checked end to end with a WebSocket library.)
func TestTunnelServesHijackingHandlers(t *testing.T) {
	n := &node{opts: Options{Log: quiet()}, handler: app()}
	n.tunnel = &http.Server{Handler: n.handler}
	in, toNode := io.Pipe()
	fromNode, out := io.Pipe()
	req := httptest.NewRequest(http.MethodConnect, "http://node", in)
	req.Header.Set(tunnelHeader, "1")
	w := &pipeWriter{w: out, header: http.Header{}}
	go n.serveTunnel(w, req)
	go io.WriteString(toNode, "GET /raw HTTP/1.1\r\nHost: mail.example.com\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\nhello\n") //nolint:errcheck
	r := bufio.NewReader(fromNode)
	status, _ := r.ReadString('\n')
	if !strings.HasPrefix(status, "HTTP/1.1 101") {
		t.Fatalf("status %q", status)
	}
	for line, _ := r.ReadString('\n'); line != "\r\n"; line, _ = r.ReadString('\n') {
	}
	if echo, _ := r.ReadString('\n'); echo != "echo: hello\n" {
		t.Fatalf("echo %q", echo)
	}
	if w.status != http.StatusOK {
		t.Fatalf("stream status %d", w.status)
	}
}

// pipeWriter: an http.ResponseWriter + Flusher writing into a pipe (the stream's response body).
type pipeWriter struct {
	w      io.Writer
	header http.Header
	status int
}

func (p *pipeWriter) Header() http.Header         { return p.header }
func (p *pipeWriter) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeWriter) WriteHeader(status int)      { p.status = status }
func (p *pipeWriter) Flush()                      {}

// Cancelling the context (SIGTERM): "draining"; the in-flight request completes; the node waits
// for the balancer to close the connection, then Serve returns.
func TestDrain(t *testing.T) {
	b := newFakeBalancer(t)
	cancel, done := serve(t, b)
	n := b.next(t)
	slow := make(chan string, 1)
	go func() {
		resp, err := n.client.Get("http://node/slow")
		if err != nil {
			slow <- err.Error()
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		slow <- string(body)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if line, err := n.control.ReadString('\n'); err != nil || line != "draining\n" {
		t.Fatalf("control: %q %v", line, err)
	}
	if got := <-slow; got != "done" {
		t.Fatalf("in-flight request: %q", got)
	}
	select {
	case <-done:
		t.Fatal("Serve returned before the balancer closed the connection")
	case <-time.After(100 * time.Millisecond):
	}
	n.conn.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after the balancer closed")
	}
}

// The balancer never closes: the node gives up after Options.Drain.
func TestDrainTimeout(t *testing.T) {
	b := newFakeBalancer(t)
	cancel, done := serve(t, b)
	b.next(t)
	start := time.Now()
	cancel()
	select {
	case <-done:
		if d := time.Since(start); d < 900*time.Millisecond {
			t.Fatalf("returned after %s, before Drain", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after Drain")
	}
}

// A lost connection or a refused token: the node keeps reconnecting.
func TestReconnect(t *testing.T) {
	b := newFakeBalancer(t)
	b.refuse.Store(true)
	serve(t, b)
	deadline := time.Now().Add(3 * time.Second)
	for b.accepts.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d attempts while refused", b.accepts.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.refuse.Store(false)
	n := b.next(t)
	n.conn.Close() // the balancer restarts
	n2 := b.next(t)
	resp, err := n2.client.Get("http://node/who")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestFromEnv(t *testing.T) {
	t.Setenv("NODE_URL", "")
	if _, ok, err := FromEnv(quiet()); ok || err != nil {
		t.Fatal("without NODE_URL")
	}
	t.Setenv("NODE_URL", "http://proxy:7070/node")
	t.Setenv("NODE_TOKEN", "")
	t.Setenv("BUS_TOKEN", "")
	if _, _, err := FromEnv(quiet()); err == nil {
		t.Fatal("no token accepted")
	}
	t.Setenv("BUS_TOKEN", testToken)
	opts, ok, err := FromEnv(quiet())
	if !ok || err != nil || opts.Token != testToken || opts.Instance == "" {
		t.Fatalf("%+v %v %v", opts, ok, err)
	}
	if err := Serve(context.Background(), app(), Options{URL: "proxy:7070"}); err == nil {
		t.Fatal("bad URL accepted")
	}
}

// A read deadline interrupts a pending read (the HTTP/1.1 server's hijack relies on it); the
// bytes of that read are returned by the next one.
func TestStreamConnDeadline(t *testing.T) {
	pr, pw := io.Pipe()
	c := newStreamConn(pr, &pipeWriter{w: io.Discard, header: http.Header{}})
	errs := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 8))
		errs <- err
	}()
	time.Sleep(20 * time.Millisecond)
	c.SetReadDeadline(time.Unix(1, 0)) //nolint:errcheck
	select {
	case err := <-errs:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("pending read: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the deadline did not interrupt the read")
	}
	c.SetReadDeadline(time.Time{}) //nolint:errcheck
	go pw.Write([]byte("data"))    //nolint:errcheck
	buf := make([]byte, 8)
	if n, err := c.Read(buf); err != nil || string(buf[:n]) != "data" {
		t.Fatalf("next read: %q %v", buf[:n], err)
	}
}

// The bus: with a BusFunc registered the node says "bus" on the control stream; the balancer
// opens a full-duplex bus stream served by it; a stream that ends while the connection stays is
// announced again.
func TestBus(t *testing.T) {
	busRetry.Store(int64(50 * time.Millisecond))
	t.Cleanup(func() { busRetry.Store(int64(time.Second)) })
	stop := HandleBus(func(ctx context.Context, in io.Reader, out io.Writer) error {
		lines := bufio.NewScanner(in)
		for lines.Scan() {
			io.WriteString(out, "echo "+lines.Text()+"\n") //nolint:errcheck
		}
		return lines.Err()
	})
	t.Cleanup(stop)
	b := newFakeBalancer(t)
	serve(t, b)
	n := b.next(t)
	for round := range 2 {
		if line, err := n.control.ReadString('\n'); err != nil || line != "bus\n" {
			t.Fatalf("round %d control: %q %v", round, line, err)
		}
		body, send := io.Pipe()
		req, _ := http.NewRequest(http.MethodPost, "http://node"+busPath, body)
		respCh := make(chan *http.Response, 1)
		go func() {
			resp, err := n.client.Do(req)
			if err != nil {
				t.Error(err)
				close(respCh)
				return
			}
			respCh <- resp
		}()
		io.WriteString(send, "hello\n") //nolint:errcheck
		resp := <-respCh
		if resp == nil {
			t.FailNow()
		}
		if line, _ := bufio.NewReader(resp.Body).ReadString('\n'); line != "echo hello\n" {
			t.Fatalf("round %d bus: %q", round, line)
		}
		send.Close() // the stream ends: the node announces its bus again
		resp.Body.Close()
	}
}

// Without a BusFunc the node never says "bus" and refuses a bus stream.
func TestNoBus(t *testing.T) {
	b := newFakeBalancer(t)
	serve(t, b)
	n := b.next(t)
	resp, err := n.client.Post("http://node"+busPath, "", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// A write after the stream's handler returned fails instead of reaching the finished
// ResponseWriter (the HTTP/2 server panics on that).
func TestStreamConnWriteAfterFinish(t *testing.T) {
	w := &pipeWriter{w: io.Discard, header: http.Header{}}
	c := newStreamConn(strings.NewReader(""), w)
	if _, err := c.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	c.finish()
	if _, err := c.Write([]byte("b")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("write after finish: %v", err)
	}
}

// Close interrupts a pending Read and later Reads fail like a closed socket's (net.ErrClosed),
// never with the stream's error ("body closed by handler" once the handler returned).
func TestStreamConnReadAfterClose(t *testing.T) {
	pr, pw := io.Pipe()
	c := newStreamConn(pr, &pipeWriter{w: io.Discard, header: http.Header{}})
	errs := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 8))
		errs <- err
	}()
	time.Sleep(20 * time.Millisecond)
	c.Close()
	pw.CloseWithError(errors.New("body closed by handler"))
	select {
	case err := <-errs:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("pending read: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not interrupt the read")
	}
	if _, err := c.Read(make([]byte, 8)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
}
