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
// served by an in-process HTTP/1.1 server, so handlers that hijack work unchanged. The message bus
// rides the same connection: with a bus registered (HandleBus, busx does it) the node says "bus"
// on the control stream and the balancer opens a full-duplex bus stream.
//
// A node outside the server's network (a service on another machine) connects over TLS to the
// public HTTPS listener of a domain of its own site: NODE_URL=https://ci.example.com/_grey/node
// (the balancer's client of the project has remote_nodes: true). The protocol is the same.
//
// Several balancers (NODE_URL lists them, separated by spaces; Options.URLs): the node keeps a
// connection to each and serves on all of them, so every balancer reaches every instance. The
// first is the balancer of the instance's server: the bus rides only its connection (the mesh of
// balancers delivers the messages to the others) and forwarding goes through it.
//
// Keys (keys.go): a node names what it holds (Announce, Withdraw) on every connection, and any
// instance of the project reaches the holder of a key through the balancer (Forwarder).
//
// The accepting side (hub.go): a service that plays the balancer's role for nodes of its own (a
// worker, a machine with a model server) accepts them with a Hub; the nodes run the same Serve.
//
// httpx.Serve uses it when NODE_URL is set.
package nodex

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	protocol     = "grey-node/1"
	controlPath  = "/_node/control"
	tunnelHeader = "X-Node-Tunnel"
	busPath      = "/_node/bus"
)

// busRetry: the pause before a node announces its bus again after the stream ended while the
// connection stays (the balancer dropped a slow subscriber). Nanoseconds; changed by the tests.
var busRetry atomic.Int64

func init() { busRetry.Store(int64(time.Second)) }

const (
	// readTimeout: no frame from the balancer for this long means it is gone (it pings an idle
	// connection every 30 s): reconnect.
	readTimeout = 75 * time.Second
	maxBackoff  = 5 * time.Second
)

// Options of a node.
type Options struct {
	// URL of the balancer's node endpoint: http://proxy:7070/node on the server's network, or
	// https://<a domain of the project's site>/_grey/node from another machine (TLS, port 443 by
	// default; the balancer's client of the project needs remote_nodes: true).
	URL string
	// URLs: the other balancers the node connects to as well (the balancers of the other servers,
	// over their public listeners). URL is the first one: the bus and forwarding use it.
	URLs []string
	// TLSConfig for an https URL (default: the system's roots, the URL's host as the server name;
	// a ServerName set here is used for every https URL).
	TLSConfig *tls.Config
	// Token: the project's token (its bus client at the balancer).
	Token string
	// Instance: this process in the balancer's logs; default the hostname (the container id).
	Instance string
	// Drain: how long to wait, after saying "draining", for the balancer to close the connection
	// (default 25 s; the container's stop grace period must be longer: deploy gives node
	// services 30 s, Docker's default is 10 s).
	Drain time.Duration
	// ReadyFile, when set, is created once the node first said "ready" to every balancer and
	// never removed: the container's healthcheck (`test -f`), so a rolling update waits for the new
	// node to serve (and every balancer to know its keys) before it stops the old one. A balancer
	// of another server that stays unreachable delays it by ReadyWait at most, counted from the
	// first balancer's "ready". A balancer restart later does not make the container unhealthy.
	ReadyFile string
	// ReadyWait: see ReadyFile (default 20 s).
	ReadyWait time.Duration
	Log       *slog.Logger
}

// FromEnv: the options of NODE_URL (one URL, or several separated by spaces: the first is the
// balancer of the instance's server) with NODE_TOKEN (else BUS_TOKEN), NODE_INSTANCE (else the
// hostname) and NODE_READY_FILE; ok is false without NODE_URL (the service listens on its port as before).
func FromEnv(log *slog.Logger) (Options, bool, error) {
	urls := strings.Fields(os.Getenv("NODE_URL"))
	if len(urls) == 0 {
		return Options{}, false, nil
	}
	token := cmp.Or(os.Getenv("NODE_TOKEN"), os.Getenv("BUS_TOKEN"))
	if token == "" {
		return Options{}, false, errors.New("NODE_URL is set but neither NODE_TOKEN nor BUS_TOKEN is")
	}
	host, _ := os.Hostname()
	return Options{URL: urls[0], URLs: urls[1:], Token: token, Instance: cmp.Or(os.Getenv("NODE_INSTANCE"), host),
		ReadyFile: os.Getenv("NODE_READY_FILE"), Log: log}, true, nil
}

// parseURL: a balancer's node endpoint.
func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !slices.Contains([]string{"http", "ws", "https", "wss"}, u.Scheme) {
		return nil, fmt.Errorf("nodex: URL %q: http://host:port/node or https://domain/_grey/node expected", raw)
	}
	return u, nil
}

// Serve serves h as a node of every balancer of opts until ctx is cancelled and the node is
// drained from all of them; it reconnects to each (pause growing up to 5 s) whenever its
// connection is lost or refused. It returns nil after the drain, an error only for invalid options.
func Serve(ctx context.Context, h http.Handler, opts Options) error {
	raw := append([]string{opts.URL}, opts.URLs...)
	urls := make([]*url.URL, 0, len(raw))
	for _, r := range raw {
		u, err := parseURL(r)
		if err != nil {
			return err
		}
		urls = append(urls, u)
	}
	opts.Drain = cmp.Or(opts.Drain, 25*time.Second)
	opts.ReadyWait = cmp.Or(opts.ReadyWait, 20*time.Second)
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	state := &serveState{opts: opts, balancers: len(urls), ready: map[int]bool{}}
	tunnel := &http.Server{Handler: h, ErrorLog: slog.NewLogLogger(opts.Log.Handler(), slog.LevelDebug)}
	var wg sync.WaitGroup
	for i, u := range urls {
		n := &node{opts: opts, url: u, index: i, handler: h, tunnel: tunnel, state: state}
		if len(urls) > 1 {
			n.opts.Log = opts.Log.With("balancer", u.Host)
		}
		wg.Go(func() { n.run(ctx) })
	}
	wg.Wait()
	state.stop()
	return nil
}

// run keeps the node connected to its balancer until ctx is cancelled and the node is drained.
func (n *node) run(ctx context.Context) {
	opts := n.opts
	backoff := 100 * time.Millisecond
	for {
		connected, err := n.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = 100 * time.Millisecond // it was serving: reconnect at once
		}
		opts.Log.Warn("node: disconnected from the balancer, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

type node struct {
	opts Options
	url  *url.URL
	// index of the balancer in the options' list: 0 is the balancer of the instance's server.
	index   int
	handler http.Handler
	tunnel  *http.Server
	state   *serveState
}

// primary: the balancer of the instance's server (the bus rides its connection).
func (n *node) primary() bool { return n.index == 0 }

// serveState: what the connections to the balancers share — when the node is ready.
type serveState struct {
	opts      Options
	balancers int
	mu        sync.Mutex
	ready     map[int]bool // the balancers the node has said "ready" to
	wait      *time.Timer  // ReadyWait, from the first balancer's "ready"
	once      sync.Once
}

// markReady: the node said "ready" to balancer i; the ready file once every balancer has heard
// it, or ReadyWait after the first balancer has.
func (s *serveState) markReady(i int) {
	if s.opts.ReadyFile == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready[i] = true
	switch {
	case len(s.ready) == s.balancers:
		go s.writeReady()
	case i == 0 && s.wait == nil:
		s.wait = time.AfterFunc(s.opts.ReadyWait, func() {
			s.mu.Lock()
			var missing []int
			for j := range s.balancers {
				if !s.ready[j] {
					missing = append(missing, j)
				}
			}
			s.mu.Unlock()
			s.opts.Log.Warn("node: ready without every balancer", "missing", missing, "after", s.opts.ReadyWait)
			s.writeReady()
		})
	}
}

func (s *serveState) writeReady() {
	s.once.Do(func() {
		if err := os.WriteFile(s.opts.ReadyFile, []byte("ready\n"), 0o644); err != nil {
			s.opts.Log.Warn("node: ready file", "path", s.opts.ReadyFile, "err", err)
		}
	})
}

func (s *serveState) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wait != nil {
		s.wait.Stop()
	}
}

// session: one connection, until it ends; connected tells whether it got as far as serving.
func (n *node) session(ctx context.Context) (connected bool, err error) {
	conn, err := n.dial(ctx)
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
	n.opts.Log.Info("node: connected to the balancer", "url", n.url.String(), "instance", n.opts.Instance)
	<-c.done
	if ctx.Err() != nil {
		return true, nil
	}
	return true, errors.New("connection closed")
}

// dial opens the connection: plain TCP, or TLS (HTTP/1.1: the upgrade is an HTTP/1.1 request)
// for an https URL.
func (n *node) dial(ctx context.Context) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if n.url.Scheme != "https" && n.url.Scheme != "wss" {
		return d.DialContext(ctx, "tcp", n.url.Host)
	}
	cfg := &tls.Config{}
	if n.opts.TLSConfig != nil {
		cfg = n.opts.TLSConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = n.url.Hostname()
	}
	cfg.NextProtos = []string{"http/1.1"}
	host := n.url.Host
	if n.url.Port() == "" {
		host = net.JoinHostPort(n.url.Hostname(), "443")
	}
	return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", host)
}

// hostHeader: the URL's host; over TLS with TLSConfig.ServerName set, that name (and the URL's
// port): the balancer routes the upgrade by the site's domain, as it chose the certificate.
func (n *node) hostHeader() string {
	tlsURL := n.url.Scheme == "https" || n.url.Scheme == "wss"
	if !tlsURL || n.opts.TLSConfig == nil || n.opts.TLSConfig.ServerName == "" {
		return n.url.Host
	}
	if port := n.url.Port(); port != "" {
		return net.JoinHostPort(n.opts.TLSConfig.ServerName, port)
	}
	return n.opts.TLSConfig.ServerName
}

// upgrade sends GET /node and reads the 101; the reader keeps what follows it (the balancer's
// HTTP/2 preface may come in the same packet).
func (n *node) upgrade(conn net.Conn) (*bufio.Reader, error) {
	conn.SetDeadline(time.Now().Add(10 * time.Second)) //nolint:errcheck
	defer conn.SetDeadline(time.Time{})                //nolint:errcheck
	req, _ := http.NewRequest(http.MethodGet, (&url.URL{Scheme: "http", Host: n.hostHeader(), Path: n.url.Path}).String(), nil)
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

// BusFunc serves one bus stream of the balancer's message bus (its bus.go): in carries the
// balancer's frames, out takes the node's (every Write is sent at once), one JSON frame per line.
// It returns when in ends or ctx is done (the stream or the connection closed).
type BusFunc func(ctx context.Context, in io.Reader, out io.Writer) error

// bus: the process's bus (one per process, like its node) and the control streams of its node
// connections, which announce it.
var bus struct {
	mu       sync.Mutex
	fn       BusFunc
	controls map[*control]struct{}
}

// HandleBus makes fn the process's channel to the balancer's message bus over its node
// connection (busx does this when NODE_URL is set): every connection announces "bus" on its
// control stream, the balancer opens a bus stream and fn serves it; after a reconnect, the next
// one. stop withdraws fn (open streams end with their contexts).
func HandleBus(fn BusFunc) (stop func()) {
	bus.mu.Lock()
	bus.fn = fn
	controls := make([]*control, 0, len(bus.controls))
	for ctl := range bus.controls {
		controls = append(controls, ctl)
	}
	bus.mu.Unlock()
	for _, ctl := range controls {
		ctl.announceBus()
	}
	return func() {
		bus.mu.Lock()
		bus.fn = nil
		bus.mu.Unlock()
	}
}

func busFunc() BusFunc {
	bus.mu.Lock()
	defer bus.mu.Unlock()
	return bus.fn
}

// control: the writer of a connection's control stream.
type control struct {
	mu       sync.Mutex
	w        io.Writer
	draining bool
	closed   bool
}

func (ctl *control) line(text string) {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	if ctl.closed {
		return
	}
	if text == "draining" {
		ctl.draining = true
	}
	io.WriteString(ctl.w, text+"\n") //nolint:errcheck
	ctl.w.(http.Flusher).Flush()
}

// announceBus asks the balancer to open a bus stream (not while draining: the node is leaving).
func (ctl *control) announceBus() {
	ctl.mu.Lock()
	skip := ctl.draining || ctl.closed
	ctl.mu.Unlock()
	if !skip && busFunc() != nil {
		ctl.line("bus")
	}
}

// serveStream: the control stream, tunnels, and the service's requests.
func (n *node) serveStream(ctx context.Context, c *nodeConn) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == controlPath && r.Method == http.MethodGet:
			n.control(ctx, c, w, r)
		case r.URL.Path == busPath && r.Method == http.MethodPost:
			n.serveBus(c, w, r)
		case r.Method == http.MethodConnect && r.Header.Get(tunnelHeader) != "":
			n.serveTunnel(w, r)
		case r.Method == http.MethodConnect && r.Header.Get(portHeader) != "":
			n.servePort(w, r)
		default:
			n.handler.ServeHTTP(w, r)
		}
	})
}

func (n *node) control(ctx context.Context, c *nodeConn, w http.ResponseWriter, r *http.Request) {
	ctl := &control{w: w}
	if n.primary() {
		c.setControl(ctl)
		bus.mu.Lock()
		if bus.controls == nil {
			bus.controls = map[*control]struct{}{}
		}
		bus.controls[ctl] = struct{}{}
		bus.mu.Unlock()
	}
	defer func() {
		bus.mu.Lock()
		delete(bus.controls, ctl)
		bus.mu.Unlock()
		removeKeyControl(ctl)
		ctl.mu.Lock()
		ctl.closed = true // the handler's writer is not used after it returns
		ctl.mu.Unlock()
	}()
	ctl.line("ready")
	addKeyControl(ctl) // the keys held so far, then every change
	n.state.markReady(n.index)
	if n.primary() {
		ctl.announceBus()
	}
	select {
	case <-r.Context().Done():
		return
	case <-ctx.Done():
	}
	ctl.line("draining")
	n.opts.Log.Info("node: draining")
	select {
	case <-c.done: // the balancer closed it: every answer was read
	case <-time.After(n.opts.Drain):
		n.opts.Log.Warn("node: the balancer did not close the connection in time, closing", "after", n.opts.Drain)
		c.Close()
	}
}

// serveBus serves a bus stream opened by the balancer with the process's BusFunc. A stream that
// ends while the connection stays is announced again (the balancer dropped it, e.g. as slow).
func (n *node) serveBus(c *nodeConn, w http.ResponseWriter, r *http.Request) {
	fn := busFunc()
	if fn == nil {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	out := &flushWriter{w: w}
	err := fn(r.Context(), r.Body, out)
	out.finish()
	n.opts.Log.Info("node: bus stream ended", "err", err)
	if ctl := c.getControl(); ctl != nil {
		time.AfterFunc(time.Duration(busRetry.Load()), func() {
			select {
			case <-c.done:
			default:
				ctl.announceBus()
			}
		})
	}
}

// flushWriter: a stream's response, every Write sent at once (serialized: one frame per Write).
// After finish (the handler returns) writes fail: a publish racing the end of the stream must
// not reach the finished ResponseWriter.
type flushWriter struct {
	mu       sync.Mutex
	w        http.ResponseWriter
	finished bool
}

func (f *flushWriter) finish() {
	f.mu.Lock()
	f.finished = true
	f.mu.Unlock()
}

func (f *flushWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.finished {
		return 0, net.ErrClosed
	}
	n, err := f.w.Write(p)
	if err == nil {
		f.w.(http.Flusher).Flush()
	}
	return n, err
}

// serveTunnel serves the raw HTTP/1.1 connection carried by a CONNECT stream.
func (n *node) serveTunnel(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	s := newStreamConn(r.Body, w)
	defer s.finish()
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

	mu  sync.Mutex
	ctl *control
}

func (c *nodeConn) setControl(ctl *control) {
	c.mu.Lock()
	c.ctl = ctl
	c.mu.Unlock()
}

func (c *nodeConn) getControl() *control {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ctl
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
	r   io.Reader
	w   http.ResponseWriter
	wmu sync.Mutex
	// finished: the stream's handler returned; its ResponseWriter must not be used any more
	// (the HTTP/2 server panics), so writes fail.
	finished bool
	done     chan struct{}
	once     sync.Once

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

// Read after Close, or a Read that Close interrupts, fails with net.ErrClosed like a closed
// socket's (not with the stream's own error, which servers would log as a failure).
func (c *streamConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	for {
		select {
		case <-c.done:
			c.mu.Unlock()
			return 0, net.ErrClosed
		default:
		}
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
		case <-c.done:
			return 0, net.ErrClosed
		case <-wake:
			c.mu.Lock()
		}
	}
}

func (c *streamConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.finished {
		return 0, net.ErrClosed
	}
	n, err := c.w.Write(p)
	if err == nil {
		c.w.(http.Flusher).Flush()
	}
	return n, err
}

// finish: called by the stream's handler as it returns; a write in progress completes first.
func (c *streamConn) finish() {
	c.wmu.Lock()
	c.finished = true
	c.wmu.Unlock()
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
