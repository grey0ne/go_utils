package nodex

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The accepting side (hub.go): a service playing the balancer's role (deploy proxy/NODES.md 1, 2,
// 5, 10) for nodes of its own — machines that connect to it with Serve (a worker, a machine with
// a local model server) and answer the requests it sends them. The node's side is unchanged: the
// same Serve, Options and protocol; its URL is the service's connect path
// (NODE_URL=https://<the service's domain>/<path>).
//
// The Hub authenticates the upgrade (Authenticate: the token → the node's id), opens the control
// stream, waits for "ready", lets the service check the node (Ready: e.g. ask its status) and
// registers it under its id (a reconnect replaces and closes the previous connection of the id).
// The service sends requests to a node with Peer.RoundTrip / Client or Hub.Client(id); HTTP/2
// pings find a node gone without closing. A node saying "draining" gets no new requests and is
// closed once its answers are read; Shutdown closes every connection once idle (the nodes
// reconnect to another instance). Upgrades (tunnels) and the bus are the balancer's only: a Hub
// sends ordinary requests.
//
// What a node holds is its keys (Announce on the node's side): Peer.Keys and HubOptions.Key.
// The rest — where nodes are recorded, which node gets a request, reaching a node held by
// another instance of the service (Forwarder with a key the holder announces) — is the service's.

// ErrNotConnected: the node has no ready connection here (never connected, gone, or draining).
var ErrNotConnected = errors.New("nodex: the node is not connected")

// Refusal is an Authenticate error answered to the node as is: its status and message.
type Refusal struct {
	Status  int
	Message string
}

func (e *Refusal) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

// Refuse: an Authenticate error answering the upgrade with status and message (401 an unknown
// token, 403 a disabled node; the node logs the message and retries).
func Refuse(status int, message string) error { return &Refusal{Status: status, Message: message} }

// maxPeerKeys: the keys one connection may hold (the balancer's limit).
const maxPeerKeys = 100_000

// HubOptions of a Hub of nodes whose service-side value is N (e.g. the node's database record).
type HubOptions[N any] struct {
	// Authenticate the upgrade: token is its bearer token ("" if none). It returns the node's
	// id (one connection per id) and value. A *Refusal is answered as is, another error is
	// logged and answered 503. Required.
	Authenticate func(r *http.Request, token string) (id string, node N, err error)
	// Ready, when set, is called when the node said "ready", before it is registered — check it
	// (ask its status, its version; record the connection). An error closes the connection. Its
	// context ends with the connection; ReadyTimeout covers it too.
	Ready func(ctx context.Context, p *Peer[N]) error
	// Connected, when set, is called once the node is registered (its previous connection
	// closed) and served. Called on the connection's goroutine: start longer work in your own.
	Connected func(p *Peer[N])
	// Disconnected, when set, is called when a registered connection ended; current is false
	// when a newer connection of the same id replaced it (then the node is still connected).
	Disconnected func(p *Peer[N], current bool)
	// Key, when set, is called for every key the node announces (held) or withdraws (!held)
	// on a registered connection, and for its keys still held when it ends (!held).
	Key func(p *Peer[N], key string, held bool)
	// ReadyTimeout: a connected node must say "ready" and pass Ready within it (default 30 s).
	ReadyTimeout time.Duration
	// PingInterval: an idle connection is pinged this often (default 30 s; a node gives up on
	// a connection silent for 75 s) and closed when a ping is not answered in PingTimeout
	// (default 15 s).
	PingInterval time.Duration
	PingTimeout  time.Duration
	Log          *slog.Logger
}

// Hub accepts nodes (it is the http.Handler of the connect path, GET) and keeps the connected
// ones. Mount it outside CSRF protection and error pages: the nodes are bearer-authenticated
// machines, and the handler hijacks the connection.
type Hub[N any] struct {
	opts HubOptions[N]

	mu       sync.Mutex
	peers    map[string]*Peer[N] // the registered connection of each id
	all      map[*Peer[N]]struct{}
	stopping bool
	wg       sync.WaitGroup
}

// NewHub: a hub with opts (Authenticate required).
func NewHub[N any](opts HubOptions[N]) *Hub[N] {
	if opts.Authenticate == nil {
		panic("nodex: HubOptions.Authenticate is required")
	}
	opts.ReadyTimeout = cmp.Or(opts.ReadyTimeout, 30*time.Second)
	opts.PingInterval = cmp.Or(opts.PingInterval, 30*time.Second)
	opts.PingTimeout = cmp.Or(opts.PingTimeout, 15*time.Second)
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Hub[N]{opts: opts, peers: map[string]*Peer[N]{}, all: map[*Peer[N]]struct{}{}}
}

// Peer: the node's ready connection, nil if none.
func (h *Hub[N]) Peer(id string) *Peer[N] {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peers[id]
}

// Peers: the ready connections, by id.
func (h *Hub[N]) Peers() []*Peer[N] {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := slices.Sorted(maps.Keys(h.peers))
	out := make([]*Peer[N], 0, len(ids))
	for _, id := range ids {
		out = append(out, h.peers[id])
	}
	return out
}

// RoundTrip sends r to the node id (r's path is the node's): ErrNotConnected without a ready
// connection.
func (h *Hub[N]) RoundTrip(id string, r *http.Request) (*http.Response, error) {
	p := h.Peer(id)
	if p == nil {
		return nil, ErrNotConnected
	}
	return p.RoundTrip(r)
}

// Client: an http.Client whose requests go to the node id's connection of the moment (the URL's
// scheme and host are ignored: http://node/run); no timeout of its own (the request's context).
func (h *Hub[N]) Client(id string) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) { return h.RoundTrip(id, r) })}
}

// Shutdown: the service stops — new nodes are refused (503), every connection is closed once
// its requests are done (or when ctx ends), so the nodes reconnect to another instance. It
// returns when every connection's handler has.
func (h *Hub[N]) Shutdown(ctx context.Context) {
	h.mu.Lock()
	h.stopping = true
	all := slices.Collect(maps.Keys(h.all))
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range all {
		wg.Go(func() { p.closeWhenIdle(ctx) })
	}
	wg.Wait()
	h.wg.Wait()
}

// ServeHTTP accepts a node: authenticate, 101, then the connection until it ends.
func (h *Hub[N]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "GET with Upgrade: "+protocol+" expected", http.StatusMethodNotAllowed)
		return
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id, node, err := h.opts.Authenticate(r, strings.TrimSpace(token))
	if err != nil {
		if ref, ok := errors.AsType[*Refusal](err); ok {
			http.Error(w, ref.Message, ref.Status)
			return
		}
		h.opts.Log.Error("nodex: authenticate a node", "err", err)
		http.Error(w, "try again later", http.StatusServiceUnavailable)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), protocol) {
		http.Error(w, "Upgrade: "+protocol+" expected (go_utils nodex)", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	stopping := h.stopping
	if !stopping {
		h.wg.Add(1)
	}
	h.mu.Unlock()
	if stopping {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	defer h.wg.Done()
	log := h.opts.Log.With("node", id)
	netConn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		log.Error("nodex: hijack", "err", err)
		return
	}
	_ = netConn.SetDeadline(time.Time{})
	if _, err := fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\n\r\n", protocol); err != nil || brw.Flush() != nil {
		netConn.Close()
		return
	}
	if brw.Reader.Buffered() > 0 { // the node waits for 101; HTTP/2 starts with our preface
		netConn.Close()
		return
	}
	p := h.newPeer(id, node, r, netConn)
	h.mu.Lock()
	if h.stopping { // Shutdown began meanwhile (it closes only the connections it saw)
		h.mu.Unlock()
		netConn.Close()
		return
	}
	h.all[p] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.all, p)
		h.mu.Unlock()
	}()
	p.serve(log)
}

// Peer: a node's connection to the hub.
type Peer[N any] struct {
	h         *Hub[N]
	id        string
	node      N
	session   string
	header    http.Header
	netConn   net.Conn
	transport *http.Transport
	ctx       context.Context
	cancel    context.CancelFunc
	draining  atomic.Bool
	inFlight  atomic.Int64
	closeOnce sync.Once
	closed    chan struct{}

	mu   sync.Mutex
	keys map[string]struct{}
}

func (h *Hub[N]) newPeer(id string, node N, r *http.Request, netConn net.Conn) *Peer[N] {
	p := &Peer[N]{h: h, id: id, node: node, session: newSessionID(), header: r.Header.Clone(), netConn: netConn,
		closed: make(chan struct{}), keys: map[string]struct{}{}}
	p.ctx, p.cancel = context.WithCancel(context.WithoutCancel(r.Context()))
	var used atomic.Bool
	p.transport = &http.Transport{
		Proxy: nil,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if used.Swap(true) {
				p.Close() // the HTTP/2 connection broke: the node is gone
				return nil, ErrNotConnected
			}
			return netConn, nil
		},
		HTTP2:              &http.HTTP2Config{SendPingTimeout: h.opts.PingInterval, PingTimeout: h.opts.PingTimeout},
		DisableCompression: true, // the node's bytes are relayed as they are
	}
	p.transport.Protocols = new(http.Protocols)
	p.transport.Protocols.SetUnencryptedHTTP2(true)
	return p
}

// ID: the node's id (Authenticate's).
func (p *Peer[N]) ID() string { return p.id }

// Node: the node's value (Authenticate's).
func (p *Peer[N]) Node() N { return p.node }

// Session: this connection's id (random, unique): tells a reconnect from the connection it replaced.
func (p *Peer[N]) Session() string { return p.session }

// Instance: the node's X-Node-Instance (its hostname, for logs).
func (p *Peer[N]) Instance() string { return p.header.Get("X-Node-Instance") }

// Header: the headers of the node's upgrade request (a copy).
func (p *Peer[N]) Header() http.Header { return p.header.Clone() }

// Context ends when the connection does.
func (p *Peer[N]) Context() context.Context { return p.ctx }

// Done is closed when the connection ends.
func (p *Peer[N]) Done() <-chan struct{} { return p.closed }

// Draining: the node said "draining" or the hub shuts down: no new requests.
func (p *Peer[N]) Draining() bool { return p.draining.Load() }

// InFlight: the requests sent whose answers are not read to their end (closed) yet.
func (p *Peer[N]) InFlight() int64 { return p.inFlight.Load() }

// Keys: what the node holds (its announced keys), sorted.
func (p *Peer[N]) Keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.keys))
}

// Client: an http.Client sending to this connection (see Hub.Client).
func (p *Peer[N]) Client() *http.Client { return &http.Client{Transport: p} }

// RoundTrip sends r over the connection (r's path is the node's; scheme and host are set to
// http://node). ErrNotConnected once the connection drains or is closed. The answer counts as
// in flight until its body is closed: close it.
func (p *Peer[N]) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.draining.Load() {
		return nil, ErrNotConnected
	}
	select {
	case <-p.closed:
		return nil, ErrNotConnected
	default:
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = "http", "node", "node"
	p.inFlight.Add(1)
	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		p.done()
		select {
		case <-p.closed:
			return nil, ErrNotConnected
		default:
		}
		return nil, err
	}
	resp.Body = &doneOnClose{ReadCloser: resp.Body, done: p.done}
	return resp, nil
}

// Close ends the connection now (the node reconnects: e.g. it was disabled, its token replaced).
func (p *Peer[N]) Close() {
	p.closeOnce.Do(func() {
		close(p.closed)
		p.cancel()
		p.netConn.Close()
		p.transport.CloseIdleConnections()
	})
}

// done: an answer was read; a draining connection with none left is closed.
func (p *Peer[N]) done() {
	if p.inFlight.Add(-1) == 0 && p.draining.Load() {
		p.Close()
	}
}

// closeWhenIdle: no new requests; closed once the ones in flight are done or ctx ends.
func (p *Peer[N]) closeWhenIdle(ctx context.Context) {
	p.draining.Store(true)
	if p.inFlight.Load() == 0 {
		p.Close()
		return
	}
	select {
	case <-p.closed:
	case <-ctx.Done():
		p.Close()
	}
}

// serve reads the control stream until the connection ends.
func (p *Peer[N]) serve(log *slog.Logger) {
	h := p.h
	log = log.With("connection", p.session)
	defer p.Close()
	timer := time.AfterFunc(h.opts.ReadyTimeout, func() {
		log.Warn("nodex: the node was not ready in time, closing")
		p.Close()
	})
	defer timer.Stop()
	req, _ := http.NewRequestWithContext(p.ctx, http.MethodGet, "http://node"+controlPath, nil)
	resp, err := p.transport.RoundTrip(req)
	if err != nil {
		log.Warn("nodex: control stream", "err", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Warn("nodex: control stream refused", "status", resp.StatusCode)
		return
	}
	lines := bufio.NewScanner(resp.Body)
	registered := false
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		switch {
		case line == "ready":
			if registered {
				continue
			}
			if h.opts.Ready != nil {
				if err := h.opts.Ready(p.ctx, p); err != nil {
					log.Warn("nodex: node refused", "err", err)
					return
				}
			}
			if !timer.Stop() {
				return // timed out meanwhile: closed
			}
			if !p.register() {
				return
			}
			registered = true
			defer p.unregister()
			if h.opts.Key != nil {
				for _, key := range p.Keys() {
					h.opts.Key(p, key, true)
				}
			}
			if h.opts.Connected != nil {
				h.opts.Connected(p)
			}
		case line == "draining":
			p.draining.Store(true)
			log.Info("nodex: node draining", "in_flight", p.inFlight.Load())
			if p.inFlight.Load() == 0 {
				return
			}
		case line == "" || line == "bus": // the bus is the balancer's
		case strings.HasPrefix(line, "key "), strings.HasPrefix(line, "unkey "):
			verb, key, _ := strings.Cut(line, " ")
			p.key(log, key, verb == "key", registered)
		default:
			log.Warn("nodex: unknown control line", "line", line)
		}
	}
}

// register makes p the node's connection; the previous one is closed. False when the hub
// shuts down.
func (p *Peer[N]) register() bool {
	h := p.h
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return false
	}
	previous := h.peers[p.id]
	h.peers[p.id] = p
	h.mu.Unlock()
	if previous != nil {
		previous.Close() // the node reconnected: its old connection is dead on its side
	}
	return true
}

func (p *Peer[N]) unregister() {
	h := p.h
	h.mu.Lock()
	current := h.peers[p.id] == p
	if current {
		delete(h.peers, p.id)
	}
	h.mu.Unlock()
	if h.opts.Key != nil {
		for _, key := range p.Keys() {
			h.opts.Key(p, key, false)
		}
	}
	if h.opts.Disconnected != nil {
		h.opts.Disconnected(p, current)
	}
}

// key: a key line; reported to HubOptions.Key once the connection is registered (the keys
// read before are reported when it registers).
func (p *Peer[N]) key(log *slog.Logger, key string, held, registered bool) {
	if !validKey(key) {
		log.Warn("nodex: invalid key", "key", key)
		return
	}
	p.mu.Lock()
	_, had := p.keys[key]
	switch {
	case held && !had && len(p.keys) >= maxPeerKeys:
		p.mu.Unlock()
		log.Warn("nodex: too many keys", "key", key)
		return
	case held:
		p.keys[key] = struct{}{}
	default:
		delete(p.keys, key)
	}
	p.mu.Unlock()
	if held != had && registered && p.h.opts.Key != nil {
		p.h.opts.Key(p, key, held)
	}
}

type doneOnClose struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *doneOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
