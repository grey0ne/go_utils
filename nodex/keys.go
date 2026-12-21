package nodex

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
)

// Keys and forwarding (deploy/proxy/NODES.md 10–12). An instance names what it holds — a
// connection of a client of its own, e.g. "agentplatform.node.42" for the instance one of the
// agent platform's machines is connected to — with Announce, and every balancer it is connected
// to routes the key to it; any instance of the project reaches the holder with a Forwarder
// request through the balancer of its server. Keys are the process's (like its bus): announced on
// every connection, again after every reconnect, never while draining (the balancer drops a
// draining node's keys itself).

// ErrInvalidKey: a key is dot-separated segments of [a-z0-9_-], at most 200 bytes (the rule of
// the balancer's channel names).
var ErrInvalidKey = errors.New("nodex: invalid key")

// ErrNoHolder: no instance held the key within the balancer's hold time (10 s).
var ErrNoHolder = errors.New("nodex: no node holds the key")

// keyName: the balancer's rule (proxy validChannel; busx.ValidChannel, not imported: busx
// imports nodex).
var keyName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

func validKey(key string) bool { return len(key) <= 200 && keyName.MatchString(key) }

const (
	forwardPrefix          = "/_node/forward"
	keyHeader              = "X-Node-Key"
	forwardErrorHeader     = "X-Node-Forward-Error"
	forwardErrorNoKey      = "no-key"
	maxForwardErrorPayload = 512
)

var keys struct {
	mu       sync.Mutex
	held     map[string]struct{}
	controls map[*control]struct{}
}

// Announce: this process holds key — every balancer routes it here (now and after reconnects)
// until Withdraw. Announcing a held key again changes nothing here, but it is not sent again:
// another instance's later announcement of the same key wins at the balancer.
func Announce(key string) error {
	if !validKey(key) {
		return fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	keys.mu.Lock()
	defer keys.mu.Unlock()
	if _, ok := keys.held[key]; ok {
		return nil
	}
	if keys.held == nil {
		keys.held = map[string]struct{}{}
	}
	keys.held[key] = struct{}{}
	for ctl := range keys.controls {
		ctl.say("key " + key)
	}
	return nil
}

// Withdraw: this process no longer holds key (the balancers forget it only while this process
// is its holder).
func Withdraw(key string) {
	keys.mu.Lock()
	defer keys.mu.Unlock()
	if _, ok := keys.held[key]; !ok {
		return
	}
	delete(keys.held, key)
	for ctl := range keys.controls {
		ctl.say("unkey " + key)
	}
}

// addKeyControl sends the held keys on a new control stream and every later change.
func addKeyControl(ctl *control) {
	keys.mu.Lock()
	defer keys.mu.Unlock()
	if keys.controls == nil {
		keys.controls = map[*control]struct{}{}
	}
	keys.controls[ctl] = struct{}{}
	for key := range keys.held {
		ctl.say("key " + key)
	}
}

func removeKeyControl(ctl *control) {
	keys.mu.Lock()
	defer keys.mu.Unlock()
	delete(keys.controls, ctl)
}

// say writes a line unless the connection drains or is closed.
func (ctl *control) say(text string) {
	ctl.mu.Lock()
	skip := ctl.draining || ctl.closed
	ctl.mu.Unlock()
	if !skip {
		ctl.line(text)
	}
}

// Forwarder sends requests to the holder of a key through the internal listener of the balancer
// of the instance's server. The holder sees the request's method, path, query, headers and body;
// Authorization carries the project's token to the balancer and is removed there, so a service
// authenticates forwarded requests with a header of its own (a key derived from its secret): the
// balancer vouches for nothing. No timeout: the request's context ends it (a stream may be long).
type Forwarder struct {
	base   string // http://proxy:7070/_node/forward
	token  string
	client *http.Client
}

// NewForwarder: the forwarder of a node's options; their first URL must be the internal listener
// of a balancer (http://proxy:7070/node) — a node connected only from outside cannot forward.
func NewForwarder(opts Options) (*Forwarder, error) {
	u, err := parseURL(opts.URL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "ws" {
		return nil, fmt.Errorf("nodex: forwarding needs the internal listener of the balancer (http://proxy:7070/node), not %s", opts.URL)
	}
	if opts.Token == "" {
		return nil, errors.New("nodex: forwarding needs the project's token")
	}
	return &Forwarder{
		base:   "http://" + u.Host + forwardPrefix,
		token:  opts.Token,
		client: &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 64, DisableCompression: true}},
	}, nil
}

// ForwarderFromEnv: NewForwarder of FromEnv's options; ok is false without NODE_URL.
func ForwarderFromEnv() (*Forwarder, bool, error) {
	opts, ok, err := FromEnv(nil)
	if !ok || err != nil {
		return nil, ok, err
	}
	f, err := NewForwarder(opts)
	return f, err == nil, err
}

// Do sends req to the holder of key: req.URL's path and query are the holder's (the scheme and
// host are ignored). ErrNoHolder when no instance held the key in time; any other answer, a 5xx
// of the holder included, is returned as is.
func (f *Forwarder) Do(req *http.Request, key string) (*http.Response, error) {
	if !validKey(key) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	target, err := url.Parse(f.base + req.URL.EscapedPath())
	if err != nil {
		return nil, err
	}
	target.RawQuery = req.URL.RawQuery
	out := req.Clone(req.Context())
	out.URL = target
	out.Host = ""
	out.RequestURI = ""
	out.Header.Set("Authorization", "Bearer "+f.token)
	out.Header.Set(keyHeader, key)
	resp, err := f.client.Do(out)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get(forwardErrorHeader) == forwardErrorNoKey {
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxForwardErrorPayload)) //nolint:errcheck
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNoHolder, key)
	}
	return resp, nil
}

// Transport: an http.RoundTripper sending every request to the holder of key (an http.Client
// whose requests are the holder's), ErrNoHolder as its error.
func (f *Forwarder) Transport(key string) http.RoundTripper {
	return roundTripper(func(r *http.Request) (*http.Response, error) { return f.Do(r, key) })
}

type roundTripper func(*http.Request) (*http.Response, error)

func (rt roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }
