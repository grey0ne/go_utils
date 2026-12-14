// Package busx is the client of the message bus of the shared balancer (deploy's proxy, bus.go):
// a service publishes messages to channels and receives the messages of the channels it
// subscribed to. Deploy gives a project with deploy.json bus.enabled the variables BUS_URL and
// BUS_TOKEN; its channels are "<project>.…" only (the balancer refuses the others).
//
// The transport: a service that is a node of the balancer (NODE_URL, go_utils nodex) uses its
// node connection — a bus stream the balancer opens on it (nodex.HandleBus); any other process
// keeps its own WebSocket connection to BUS_URL. The API and the delivery are the same.
//
// Delivery is at most once and nothing is stored: a message published while a subscriber is
// disconnected never reaches it, and the publisher never gets its own messages back. After every
// (re)connect, once the subscriptions are in place, the OnConnect callbacks run: the service
// resyncs there whatever it may have missed. Use the bus for notifications ("mailbox 42
// changed"), not for data that must arrive.
package busx

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/grey0ne/go_utils/nodex"
)

// ErrNotConnected: Publish while the client is not connected; the message is dropped.
var ErrNotConnected = errors.New("bus: not connected")

const (
	maxBackoff   = 30 * time.Second
	writeTimeout = 5 * time.Second
	pingInterval = 30 * time.Second
	// The balancer accepts 64 KB of data per message.
	maxFrame = 80 << 10
)

// Handler receives the data of a message. It runs on the client's read loop: it must return
// quickly (hand the work to another goroutine), or the balancer disconnects the slow client.
type Handler func(data json.RawMessage)

type Client struct {
	url, token string
	// node: the bus streams of the process's node connection (nodex) instead of a WebSocket.
	node bool
	log  *slog.Logger

	mu        sync.Mutex
	handlers  map[string][]Handler
	onConnect []func()
	conn      wire // nil while disconnected

	nextID    atomic.Int64
	connected atomic.Bool
}

type frame struct {
	Type    string          `json:"type"`
	ID      int64           `json:"id,omitempty"`
	Channel string          `json:"channel,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// New makes a client of the bus at url (ws://proxy:7070/bus) authenticating with token; Run
// connects it.
func New(url, token string, log *slog.Logger) *Client {
	return &Client{url: url, token: token, log: log, handlers: map[string][]Handler{}}
}

// NewNode makes a client over the process's node connection (nodex.Serve must serve it, e.g.
// httpx.Serve with NODE_URL): the balancer opens a bus stream on it once Run registers the
// client; the node's token is the bus token.
func NewNode(log *slog.Logger) *Client {
	return &Client{node: true, log: log, handlers: map[string][]Handler{}}
}

// FromEnv: with NODE_URL the client over the node connection (NewNode); else the client of
// BUS_URL with BUS_TOKEN; nil when neither is set (the service then works without the bus), an
// error when the token is missing.
func FromEnv(log *slog.Logger) (*Client, error) {
	if os.Getenv("NODE_URL") != "" {
		return NewNode(log), nil
	}
	url := os.Getenv("BUS_URL")
	if url == "" {
		return nil, nil
	}
	token := os.Getenv("BUS_TOKEN")
	if token == "" {
		return nil, errors.New("BUS_URL is set but BUS_TOKEN is not")
	}
	return New(url, token, log), nil
}

// Subscribe adds a handler of the channel's messages. Call it before Run, or at any time: the
// subscription is sent at once when connected and again after every reconnect.
func (c *Client) Subscribe(channel string, h Handler) {
	c.mu.Lock()
	first := len(c.handlers[channel]) == 0
	c.handlers[channel] = append(c.handlers[channel], h)
	conn := c.conn
	c.mu.Unlock()
	if first && conn != nil {
		if err := c.write(context.Background(), conn, frame{Type: "subscribe", Channel: channel, ID: c.nextID.Add(1)}); err != nil {
			c.log.Warn("bus: subscribe", "channel", channel, "err", err)
		}
	}
}

// OnConnect adds a callback run after every connect, once the subscriptions are sent: messages
// may have been missed while disconnected.
func (c *Client) OnConnect(fn func()) {
	c.mu.Lock()
	c.onConnect = append(c.onConnect, fn)
	c.mu.Unlock()
}

// Connected: whether the client is connected now.
func (c *Client) Connected() bool { return c.connected.Load() }

// Publish sends data (marshalled to JSON) to the channel's subscribers. Not connected: the
// message is dropped with ErrNotConnected. A refusal of the balancer (a channel outside the
// project's namespace) is logged, not returned: publishing does not wait for a reply.
func (c *Client) Publish(ctx context.Context, channel string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("bus: %w", err)
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrNotConnected
	}
	return c.write(ctx, conn, frame{Type: "publish", Channel: channel, Data: raw})
}

// Run keeps the client connected until ctx is done, reconnecting with a growing pause (up to
// 30 s) after a failure. A node client serves the bus streams of the node connection instead,
// each as one connection of the client.
func (c *Client) Run(ctx context.Context) {
	if c.node {
		stop := nodex.HandleBus(func(streamCtx context.Context, in io.Reader, out io.Writer) error {
			streamCtx, cancel := context.WithCancel(streamCtx)
			defer context.AfterFunc(ctx, cancel)()
			defer cancel()
			return c.stream(streamCtx, in, out)
		})
		<-ctx.Done()
		stop()
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second // it was connected for a while: a fresh failure
		}
		c.log.Warn("bus: disconnected, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// session is one WebSocket connection: subscribe, run the callbacks, read until it fails.
func (c *Client) session(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, resp, err := websocket.Dial(dialCtx, c.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.token}},
	})
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("the balancer does not know BUS_TOKEN (is the project's proxy config deployed?): %w", err)
		}
		return err
	}
	conn.SetReadLimit(maxFrame)
	sessionCtx, stop := context.WithCancel(ctx)
	defer stop()
	defer conn.CloseNow() //nolint:errcheck

	detach, err := c.attach(sessionCtx, wsWire{conn})
	if err != nil {
		return err
	}
	defer detach()
	go c.ping(sessionCtx, conn)
	for {
		_, data, err := conn.Read(sessionCtx)
		if err != nil {
			return err
		}
		c.dispatch(data)
	}
}

// stream is one bus stream of the node connection: the same as a session, one frame per line.
func (c *Client) stream(ctx context.Context, in io.Reader, out io.Writer) error {
	detach, err := c.attach(ctx, &streamWire{w: out})
	if err != nil {
		return err
	}
	defer detach()
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4<<10), maxFrame)
	for lines.Scan() {
		c.dispatch(lines.Bytes())
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.EOF
}

// attach makes w the client's connection: the subscriptions are sent, then the callbacks run
// (their resync sees every change after the subscriptions). detach forgets it.
func (c *Client) attach(ctx context.Context, w wire) (detach func(), err error) {
	c.mu.Lock()
	channels := make([]string, 0, len(c.handlers))
	for channel := range c.handlers {
		channels = append(channels, channel)
	}
	callbacks := append([]func(){}, c.onConnect...)
	c.conn = w
	c.mu.Unlock()
	c.connected.Store(true)
	detach = func() {
		c.mu.Lock()
		if c.conn == w { // a newer stream may have replaced it
			c.conn = nil
			c.connected.Store(false)
		}
		c.mu.Unlock()
	}
	for _, channel := range channels {
		if err := c.write(ctx, w, frame{Type: "subscribe", Channel: channel, ID: c.nextID.Add(1)}); err != nil {
			detach()
			return nil, err
		}
	}
	c.log.Info("bus: connected", "channels", len(channels), "via", map[bool]string{true: "node", false: "websocket"}[c.node])
	for _, fn := range callbacks {
		go fn()
	}
	return detach, nil
}

func (c *Client) dispatch(data []byte) {
	var f frame
	if err := json.Unmarshal(data, &f); err != nil {
		c.log.Warn("bus: bad frame", "err", err)
		return
	}
	switch f.Type {
	case "message":
		c.mu.Lock()
		handlers := c.handlers[f.Channel]
		c.mu.Unlock()
		for _, h := range handlers {
			h(f.Data)
		}
	case "error":
		c.log.Warn("bus: refused", "error", f.Error)
	}
}

func (c *Client) ping(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil {
				conn.Close(websocket.StatusGoingAway, "no pong") //nolint:errcheck
				return
			}
		}
	}
}

func (c *Client) write(ctx context.Context, w wire, f frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return w.write(ctx, data)
}

// wire: the connection frames are written to.
type wire interface {
	write(ctx context.Context, data []byte) error
}

type wsWire struct{ conn *websocket.Conn }

func (w wsWire) write(ctx context.Context, data []byte) error {
	return w.conn.Write(ctx, websocket.MessageText, data)
}

// streamWire: a bus stream; a frame is one line (JSON has no raw newlines), one Write each.
type streamWire struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *streamWire) write(_ context.Context, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.w.Write(append(data[:len(data):len(data)], '\n'))
	return err
}
