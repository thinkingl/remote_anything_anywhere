package transport

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Dialer and listener timeouts for the TCP fallback. The handshake itself has
// its own deadline inside serverHandshake/clientHandshake.
const tcpDialTimeout = 10 * time.Second

// TCPServer accepts inbound node connections over TLS.
//
// It exists because some networks proxy or drop UDP entirely; a node behind
// such a network cannot speak QUIC at all. The TCP path carries one stream per
// connection, which is enough for every operation the protocol performs.
type TCPServer struct {
	ln net.Listener
	id *identity.Identity

	// OnReject observes failed handshakes; see Server.OnReject.
	OnReject func(error)
}

// ListenTCP starts a TLS listener on addr.
func ListenTCP(addr string, id *identity.Identity) (*TCPServer, error) {
	tlsConf, err := serverTLS(id)
	if err != nil {
		return nil, err
	}
	ln, err := tls.Listen("tcp", addr, tlsConf)
	if err != nil {
		return nil, fmt.Errorf("transport: listen tcp on %s: %w", addr, err)
	}
	return &TCPServer{ln: ln, id: id}, nil
}

// Addr returns the bound address.
func (s *TCPServer) Addr() net.Addr { return s.ln.Addr() }

// Close stops accepting.
func (s *TCPServer) Close() error { return s.ln.Close() }

// Accept waits for the next peer that completes the identity handshake.
func (s *TCPServer) Accept(ctx context.Context) (Link, error) {
	for {
		raw, err := s.acceptConn(ctx)
		if err != nil {
			return nil, err
		}
		tlsConn, ok := raw.(*tls.Conn)
		if !ok {
			raw.Close()
			s.reject(fmt.Errorf("transport: accepted a non-TLS connection"))
			continue
		}
		if err := tlsConn.SetDeadline(time.Now().Add(tcpDialTimeout)); err != nil {
			tlsConn.Close()
			s.reject(err)
			continue
		}
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			tlsConn.Close()
			s.reject(err)
			continue
		}
		peerPub, err := peerKey(tlsConn.ConnectionState())
		if err != nil {
			tlsConn.Close()
			s.reject(err)
			continue
		}
		peer, err := serverHandshake(tlsConn, peerPub, s.id)
		if err != nil {
			tlsConn.Close()
			s.reject(err)
			continue
		}
		peer.Addr = tlsConn.RemoteAddr()
		return newTCPConn(tlsConn, peer), nil
	}
}

// acceptConn honours ctx by racing a blocking Accept against cancellation.
func (s *TCPServer) acceptConn(ctx context.Context) (net.Conn, error) {
	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := s.ln.Accept()
		ch <- result{conn, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.conn, r.err
	}
}

func (s *TCPServer) reject(err error) {
	if s.OnReject != nil {
		s.OnReject(err)
	}
}

// DialTCP connects over TLS and completes the identity handshake.
func DialTCP(ctx context.Context, addr string, id *identity.Identity) (Link, error) {
	tlsConf, err := clientTLS(id)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: tcpDialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("transport: dial tcp %s: %w", addr, err)
	}
	tlsConn := tls.Client(raw, tlsConf)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, fmt.Errorf("transport: tls handshake with %s: %w", addr, err)
	}
	peerPub, err := peerKey(tlsConn.ConnectionState())
	if err != nil {
		tlsConn.Close()
		return nil, err
	}
	peer, err := clientHandshake(tlsConn, peerPub, id)
	if err != nil {
		tlsConn.Close()
		return nil, err
	}
	peer.Addr = tlsConn.RemoteAddr()
	return newTCPConn(tlsConn, peer), nil
}

// TCPConn is a single-stream link over TLS.
type TCPConn struct {
	conn *tls.Conn
	peer Peer

	mu    sync.Mutex
	taken bool
	done  chan struct{}
	once  sync.Once
}

func newTCPConn(conn *tls.Conn, peer Peer) *TCPConn {
	return &TCPConn{conn: conn, peer: peer, done: make(chan struct{})}
}

// PeerInfo implements Link.
func (c *TCPConn) PeerInfo() Peer { return c.peer }

// Mode implements Link.
func (c *TCPConn) Mode() string { return string(ModeTCP) }

// RemoteAddr reports the peer endpoint.
func (c *TCPConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// Close closes the connection and releases anyone waiting for a stream.
func (c *TCPConn) Close() error {
	c.finish()
	return c.conn.Close()
}

func (c *TCPConn) finish() { c.once.Do(func() { close(c.done) }) }

func (c *TCPConn) takeStream() (Stream, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.taken {
		return nil, false
	}
	c.taken = true
	return &tcpStream{conn: c.conn, onClose: c.finish}, true
}

// OpenStream implements Link.
func (c *TCPConn) OpenStream(context.Context) (Stream, error) {
	if s, ok := c.takeStream(); ok {
		return s, nil
	}
	return nil, ErrStreamUsed
}

// AcceptStream implements Link.
//
// A TCP link has exactly one stream, so the first call returns it and later
// calls block until the connection ends. That keeps the same accept loop
// working for both transports.
func (c *TCPConn) AcceptStream(ctx context.Context) (Stream, error) {
	if s, ok := c.takeStream(); ok {
		return s, nil
	}
	select {
	case <-c.done:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// tcpStream is the TLS connection viewed as a stream.
type tcpStream struct {
	conn    *tls.Conn
	onClose func()
}

func (s *tcpStream) Read(p []byte) (int, error)  { return s.conn.Read(p) }
func (s *tcpStream) Write(p []byte) (int, error) { return s.conn.Write(p) }
func (s *tcpStream) SetDeadline(t time.Time) error {
	return s.conn.SetDeadline(t)
}

func (s *tcpStream) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return s.conn.Close()
}

// ensure the compiler checks the interfaces
var (
	_ Link   = (*Conn)(nil)
	_ Link   = (*TCPConn)(nil)
	_ Stream = (*tcpStream)(nil)
	_        = ed25519.PublicKeySize
)
