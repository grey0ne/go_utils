package nodex

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A port stream becomes a connection of the port's listener, with the client's address and the
// TLS the balancer terminated; the service's answer goes back on the stream.
func TestPortStream(t *testing.T) {
	l, err := Listen(2525)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := Listen(2525); err == nil {
		t.Fatal("a second listener of the same port")
	}
	n := &node{opts: Options{Log: quiet()}}
	in, toNode := io.Pipe()
	fromNode, out := io.Pipe()
	req := httptest.NewRequest(http.MethodConnect, "http://node", in)
	req.Header.Set(portHeader, "2525")
	req.Header.Set(remoteHeader, "203.0.113.7:40001")
	req.Header.Set(tlsVersionHeader, "TLS 1.3")
	req.Header.Set(tlsCipherHeader, "TLS_AES_128_GCM_SHA256")
	w := &pipeWriter{w: out, header: http.Header{}}
	done := make(chan struct{})
	go func() {
		n.servePort(w, req)
		close(done)
	}()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	addr, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || addr.String() != "203.0.113.7:40001" {
		t.Fatalf("remote %v", conn.RemoteAddr())
	}
	if info := conn.(*Conn).TLS(); info == nil || info.Version != "TLS 1.3" || info.CipherSuite != "TLS_AES_128_GCM_SHA256" {
		t.Fatalf("tls %+v", info)
	}
	go io.WriteString(toNode, "EHLO client\r\n") //nolint:errcheck
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if line != "EHLO client\r\n" {
		t.Fatalf("read %q", line)
	}
	go conn.Write([]byte("250 ok\r\n")) //nolint:errcheck
	if reply, _ := bufio.NewReader(fromNode).ReadString('\n'); reply != "250 ok\r\n" {
		t.Fatalf("reply %q", reply)
	}
	conn.Close()
	<-done
}

func TestPortWithoutListener(t *testing.T) {
	n := &node{opts: Options{Log: quiet()}}
	req := httptest.NewRequest(http.MethodConnect, "http://node", http.NoBody)
	req.Header.Set(portHeader, "2626")
	w := httptest.NewRecorder()
	n.servePort(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status %d", w.Code)
	}
}

func TestListenTCP(t *testing.T) {
	t.Setenv("NODE_URL", "")
	l, err := ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.(*net.TCPListener); !ok {
		t.Fatalf("without NODE_URL: %T", l)
	}
	l.Close()
	t.Setenv("NODE_URL", "http://proxy:7070/node")
	l, err = ListenTCP(":2727")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, ok := l.(*Listener); !ok || l.Addr().String() != ":2727" {
		t.Fatalf("with NODE_URL: %T %v", l, l.Addr())
	}
}
