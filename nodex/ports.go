package nodex

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
)

// Ports: TCP ports of the service (SMTP, IMAP…) served through the balancer. The balancer listens
// on the public port (its config `ports`, deploy's go.ports) and carries every connection to a
// node over a CONNECT stream with X-Node-Port; Listen gives the service those connections as an
// ordinary net.Listener. A connection's RemoteAddr is the client's address (*net.TCPAddr); when
// the balancer terminated TLS (TLS from the first byte, or STARTTLS of SMTP), TLS() says so.
const (
	portHeader          = "X-Node-Port"
	remoteHeader        = "X-Node-Remote"
	tlsVersionHeader    = "X-Node-TLS-Version"
	tlsCipherHeader     = "X-Node-TLS-Cipher"
	tlsServerNameHeader = "X-Node-TLS-Server-Name"
)

var ports struct {
	mu        sync.Mutex
	listeners map[int]*Listener
}

// Listener: the connections of a port, from every node connection of the process.
type Listener struct {
	port   int
	conns  chan *Conn
	closed chan struct{}
	once   sync.Once
}

// Listen registers the process as the server of the port (one listener per port). The process
// must be a node (Serve, httpx.Serve with NODE_URL) for connections to arrive.
func Listen(port int) (*Listener, error) {
	ports.mu.Lock()
	defer ports.mu.Unlock()
	if ports.listeners == nil {
		ports.listeners = map[int]*Listener{}
	}
	if _, ok := ports.listeners[port]; ok {
		return nil, fmt.Errorf("nodex: port %d is already listened on", port)
	}
	l := &Listener{port: port, conns: make(chan *Conn), closed: make(chan struct{})}
	ports.listeners[port] = l
	return l, nil
}

// ListenTCP: Listen on the port of addr (":25") when the process is a node (NODE_URL is set),
// else net.Listen as before (dev, tests).
func ListenTCP(addr string) (net.Listener, error) {
	if os.Getenv("NODE_URL") == "" {
		return net.Listen("tcp", addr)
	}
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("nodex: port of %q", addr)
	}
	return Listen(port)
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() {
		ports.mu.Lock()
		if ports.listeners[l.port] == l {
			delete(ports.listeners, l.port)
		}
		ports.mu.Unlock()
		close(l.closed)
	})
	return nil
}

func (l *Listener) Addr() net.Addr { return &net.TCPAddr{Port: l.port} }

func portListener(port int) *Listener {
	ports.mu.Lock()
	defer ports.mu.Unlock()
	return ports.listeners[port]
}

// TLSInfo: the TLS the balancer terminated for a connection (names as crypto/tls prints them).
type TLSInfo struct {
	Version     string // "TLS 1.3"
	CipherSuite string // "TLS_AES_128_GCM_SHA256"
	ServerName  string // what the client asked for (SNI), may be empty
}

// Conn: a connection of a port.
type Conn struct {
	*streamConn
	remote net.Addr
	local  net.Addr
	tls    *TLSInfo
}

func (c *Conn) RemoteAddr() net.Addr { return c.remote }
func (c *Conn) LocalAddr() net.Addr  { return c.local }

// TLS: the TLS terminated by the balancer, nil for a plain connection.
func (c *Conn) TLS() *TLSInfo { return c.tls }

// servePort hands a port stream to the port's listener as a connection, until it is closed.
func (n *node) servePort(w http.ResponseWriter, r *http.Request) {
	port, _ := strconv.Atoi(r.Header.Get(portHeader))
	l := portListener(port)
	if l == nil {
		n.opts.Log.Warn("node: a connection for a port nobody listens on", "port", port)
		http.Error(w, "no listener on this port", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	s := newStreamConn(r.Body, w)
	defer s.finish()
	conn := &Conn{streamConn: s, remote: &net.TCPAddr{}, local: &net.TCPAddr{Port: port}}
	if addr, err := netip.ParseAddrPort(r.Header.Get(remoteHeader)); err == nil {
		conn.remote = net.TCPAddrFromAddrPort(addr)
	}
	if version := r.Header.Get(tlsVersionHeader); version != "" {
		conn.tls = &TLSInfo{Version: version, CipherSuite: r.Header.Get(tlsCipherHeader), ServerName: r.Header.Get(tlsServerNameHeader)}
	}
	select {
	case l.conns <- conn:
	case <-l.closed:
		return
	case <-r.Context().Done():
		return
	}
	select {
	case <-s.done:
	case <-r.Context().Done():
	}
}
