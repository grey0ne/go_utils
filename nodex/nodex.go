// Package nodex serves a service's http.Handler as a node of the shared balancer (deploy's proxy,
// nodes.go; protocol in deploy/proxy/NODES.md): instead of listening on a port, the service opens
// one connection to the balancer and serves the requests the balancer sends over it (HTTP/2, the
// balancer is the client). Standard library only.
//
// The connection: GET /node with Upgrade: grey-node/1 and the project's token, then HTTP/2. The
// balancer's first stream is the control stream: the node answers "ready" at once and "draining"
// when ctx is cancelled (SIGTERM); the balancer sends no new requests then and closes the
// connection once it has read every answer — the node never closes it itself while draining
// (answers still queued for writing would be lost), except after Options.Drain as a safety net.
// Upgrades (WebSocket) arrive as CONNECT streams carrying the raw HTTP/1.1 connection and are
// served by an in-process HTTP/1.1 server, so handlers that hijack work unchanged.
//
// httpx.Serve uses it when NODE_URL is set.
package nodex

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	protocol     = "grey-node/1"
	controlPath  = "/_node/control"
	tunnelHeader = "X-Node-Tunnel"
	// readTimeout: no frame from the balancer for this long means it is gone (it pings an idle
	// connection every 30 s): reconnect.
	readTimeout = 75 * time.Second
	maxBackoff  = 5 * time.Second
)

// Options of a node.
type Options struct {
	// URL of the balancer's node endpoint, e.g. http://proxy:7070/node.
	URL string
	// Token: the project's token (its bus client at the balancer).
	Token string
	// Instance: this process in the balancer's logs; default the hostname (the container id).
	Instance string
	// Drain: how long to wait, after saying "draining", for the balancer to close the connection
	// (default 25 s, within Docker's default 30 s stop grace period... set the service's
	// stop_grace_period above it for long requests).
	Drain time.Duration
	Log   *slog.Logger
}

// FromEnv: the options of NODE_URL with NODE_TOKEN (else BUS_TOKEN) and NODE_INSTANCE (else the
// hostname); ok is false without NODE_URL (the service listens on its port as before).
func FromEnv(log *slog.Logger) (Options, bool, error) {
	nodeURL := os.Getenv("NODE_URL")
	if nodeURL == "" {
		return Options{}, false, nil
	}
	token := cmp.Or(os.Getenv("NODE_TOKEN"), os.Getenv("BUS_TOKEN"))
	if token == "" {
		return Options{}, false, errors.New("NODE_URL is set but neither NODE_TOKEN nor BUS_TOKEN is")
	}
	host, _ := os.Hostname()
	return Options{URL: nodeURL, Token: token, Instance: cmp.Or(os.Getenv("NODE_INSTANCE"), host), Log: log}, true, nil
}

// Serve serves h as a node until ctx is cancelled and the node is drained; it reconnects (pause
// growing up to 5 s) whenever the connection is lost or refused. It returns nil after the drain,
// an error only for invalid options.
func Serve(ctx context.Context, h http.Handler, opts Options) error {
	u, err := url.Parse(opts.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "ws") {
		return fmt.Errorf("nodex: URL %q: http://host:port/node expected", opts.URL)
	}
	opts.Drain = cmp.Or(opts.Drain, 25*time.Second)
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	n := &node{opts: opts, url: u, handler: h, tunnel: &http.Server{Handler: h, ErrorLog: slog.NewLogLogger(opts.Log.Handler(), slog.LevelDebug)}}
	backoff := 100 * time.Millisecond
	for {
		connected, err := n.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = 100 * time.Millisecond // it was serving: reconnect at once
		}
		opts.Log.Warn("node: disconnected from the balancer, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

type node struct {
	opts    Options
	url     *url.URL
	handler http.Handler
	tunnel  *http.Server
}

// session: one connection, until it ends; connected tells whether it got as far as serving.
func (n *node) session(ctx context.Context) (connected bool, err error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", n.url.Host)
	if err != nil {
		return false, err
	}
	reader, err := n.upgrade(conn)
	if err != nil {
		conn.Close()
		return false, err
	}
	c := &nodeConn{Conn: conn, r: reader, done: make(chan struct{})}
	server := &http.Server{
		Handler:  n.serveStream(ctx, c),
		ErrorLog: slog.NewLogLogger(n.opts.Log.Handler(), slog.LevelDebug),
		// No idle or read timeouts: one long-lived connection; the balancer pings it.
	}
	server.Protocols = new(http.Protocols)
	server.Protocols.SetUnencryptedHTTP2(true)
	go server.Serve(&oneConnListener{conn: c}) //nolint:errcheck // returns at once after the one Accept
	n.opts.Log.Info("node: connected to the balancer", "url", n.opts.URL, "instance", n.opts.Instance)
	<-c.done
	if ctx.Err() != nil {
		return true, nil
	}
	return true, errors.New("connection closed")
}

// upgrade sends GET /node and reads the 101; the reader keeps what follows it (the balancer's
// HTTP/2 preface may come in the same packet).
func (n *node) upgrade(conn net.Conn) (*bufio.Reader, error) {
	conn.SetDeadline(time.Now().Add(10 * time.Second)) //nolint:errcheck
	defer conn.SetDeadline(time.Time{})                //nolint:errcheck
	req, _ := http.NewRequest(http.MethodGet, (&url.URL{Scheme: "http", Host: n.url.Host, Path: n.url.Path}).String(), nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", protocol)
	req.Header.Set("Authorization", "Bearer "+n.opts.Token)
	req.Header.Set("X-Node-Instance", n.opts.Instance)
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("the balancer refused the token (is the project's proxy config with its bus client deployed?): %s", strings.TrimSpace(string(body)))
		}
		return nil, fmt.Errorf("upgrade refused: %s %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return reader, nil
}

// serveStream: the control stream, tunnels, and the service's requests.
func (n *node) serveStream(ctx context.Context, c *nodeConn) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == controlPath && r.Method == http.MethodGet:
			n.control(ctx, c, w, r)
		case r.Method == http.MethodConnect && r.Header.Get(tunnelHeader) != "":
			n.serveTunnel(w, r)
		default:
			n.handler.ServeHTTP(w, r)
		}
	})
}

func (n *node) control(ctx context.Context, c *nodeConn, w http.ResponseWriter, r *http.Request) {
	flusher := w.(http.Flusher)
	io.WriteString(w, "ready\n") //nolint:errcheck
	flusher.Flush()
	select {
	case <-r.Context().Done():
		return
	case <-ctx.Done():
	}
	io.WriteString(w, "draining\n") //nolint:errcheck
	flusher.Flush()
	n.opts.Log.Info("node: draining")
	select {
	case <-c.done: // the balancer closed it: every answer was read
	case <-time.After(n.opts.Drain):
		n.opts.Log.Warn("node: the balancer did not close the connection in time, closing", "after", n.opts.Drain)
		c.Close()
	}
}

// serveTunnel serves the raw HTTP/1.1 connection carried by a CONNECT stream.
func (n *node) serveTunnel(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	s := newStreamConn(r.Body, w)
	go n.tunnel.Serve(&oneConnListener{conn: s}) //nolint:errcheck
	select {
	case <-s.done:
	case <-r.Context().Done():
	}
}

// nodeConn: the connection, reading what the upgrade buffered first; a read deadline renewed by
// every read detects a vanished balancer; done is closed when it ends.
type nodeConn struct {
	net.Conn
	r    *bufio.Reader
	done chan struct{}
	once sync.Once
}

func (c *nodeConn) Read(p []byte) (int, error) {
	c.Conn.SetReadDeadline(time.Now().Add(readTimeout)) //nolint:errcheck
	n, err := c.r.Read(p)
	if err != nil {
		c.Close()
	}
	return n, err
}

func (c *nodeConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// streamConn: an HTTP/2 stream (request body in, flushed response out) as a net.Conn. Read
// deadlines work: the HTTP/1.1 server interrupts its background read with one when a handler
// hijacks the connection (a WebSocket upgrade) and waits until that read returns.
type streamConn struct {
	r    io.Reader
	w    http.ResponseWriter
	wmu  sync.Mutex
	done chan struct{}
	once sync.Once

	mu       sync.Mutex
	deadline time.Time
	wake     chan struct{} // closed and replaced when the deadline changes
	results  chan readResult
	reading  bool // a read of r is running in its goroutine
	leftover []byte
	err      error
}

type readResult struct {
	b   []byte
	err error
}

func newStreamConn(r io.Reader, w http.ResponseWriter) *streamConn {
	return &streamConn{r: r, w: w, done: make(chan struct{}), wake: make(chan struct{}), results: make(chan readResult, 1)}
}

func (c *streamConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	for {
		if len(c.leftover) > 0 {
			n := copy(p, c.leftover)
			c.leftover = c.leftover[n:]
			c.mu.Unlock()
			return n, nil
		}
		if c.err != nil {
			err := c.err
			c.mu.Unlock()
			return 0, err
		}
		if !c.reading {
			c.reading = true
			go func() {
				buf := make([]byte, 32<<10)
				n, err := c.r.Read(buf)
				c.results <- readResult{b: buf[:n], err: err}
			}()
		}
		deadline, wake := c.deadline, c.wake
		c.mu.Unlock()
		var expired <-chan time.Time
		if !deadline.IsZero() {
			wait := time.Until(deadline)
			if wait <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			timer := time.NewTimer(wait)
			expired = timer.C
			defer timer.Stop()
		}
		select {
		case res := <-c.results:
			c.mu.Lock()
			c.reading = false
			c.leftover = res.b
			if res.err != nil {
				c.err = res.err
			}
		case <-expired:
			return 0, os.ErrDeadlineExceeded // the read keeps running: its bytes come next time
		case <-wake:
			c.mu.Lock()
		}
	}
}

func (c *streamConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	n, err := c.w.Write(p)
	if err == nil {
		c.w.(http.Flusher).Flush()
	}
	return n, err
}

func (c *streamConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	close(c.wake)
	c.wake = make(chan struct{})
	c.mu.Unlock()
	return nil
}

func (c *streamConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }
func (c *streamConn) SetWriteDeadline(time.Time) error { return nil }
func (c *streamConn) Close() error                     { c.once.Do(func() { close(c.done) }); return nil }
func (c *streamConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *streamConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }

// oneConnListener hands out one connection; Serve then returns while the connection is served.
type oneConnListener struct {
	conn net.Conn
	once sync.Once
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.conn })
	if c != nil {
		return c, nil
	}
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return &net.TCPAddr{} }
