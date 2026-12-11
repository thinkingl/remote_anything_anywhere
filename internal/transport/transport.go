package transport

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Peer is a node whose identity has been verified on this connection.
type Peer struct {
	NodeID    identity.NodeID
	PublicKey ed25519.PublicKey
	Features  []string
	Addr      net.Addr
}

// Conn is an authenticated node-to-node connection.
type Conn struct {
	q    *quic.Conn
	Peer Peer
	id   *identity.Identity
}

// QUIC exposes the underlying connection for stream and datagram work.
func (c *Conn) QUIC() *quic.Conn { return c.q }

// Close tears the connection down.
func (c *Conn) Close() error { return c.q.CloseWithError(0, "") }

// LocalAddr reports the local endpoint.
func (c *Conn) LocalAddr() net.Addr { return c.q.LocalAddr() }

// RemoteAddr reports the peer endpoint.
func (c *Conn) RemoteAddr() net.Addr { return c.q.RemoteAddr() }

// Server accepts inbound node connections.
type Server struct {
	ln *quic.Listener
	id *identity.Identity

	// OnReject, when set, observes handshakes that failed. It must not log
	// peer-supplied data at info level: those are attacker-controlled strings.
	OnReject func(error)
}

// Listen starts a QUIC listener on addr ("host:port", ":0" for ephemeral).
func Listen(addr string, id *identity.Identity) (*Server, error) {
	tlsConf, err := serverTLS(id)
	if err != nil {
		return nil, err
	}
	ln, err := quic.ListenAddr(addr, tlsConf, defaultQUICConfig())
	if err != nil {
		return nil, fmt.Errorf("transport: listen on %s: %w", addr, err)
	}
	return &Server{ln: ln, id: id}, nil
}

// Addr returns the bound address, which resolves ":0" to a real port.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Close stops accepting.
func (s *Server) Close() error { return s.ln.Close() }

// Accept waits for the next connection that completes the identity handshake.
// Failed handshakes are dropped and retried; only listener errors stop it.
func (s *Server) Accept(ctx context.Context) (*Conn, error) {
	for {
		qc, err := s.ln.Accept(ctx)
		if err != nil {
			return nil, err
		}
		peer, err := serverHandshake(ctx, qc, s.id)
		if err != nil {
			_ = qc.CloseWithError(1, "handshake failed")
			if s.OnReject != nil {
				s.OnReject(err)
			}
			continue
		}
		peer.Addr = qc.RemoteAddr()
		return &Conn{q: qc, Peer: peer, id: s.id}, nil
	}
}

// Dial connects to addr and completes the identity handshake.
//
// 0-RTT is deliberately not used: it would reuse a previous session key and
// give up forward secrecy for the first flight (design decision A19).
func Dial(ctx context.Context, addr string, id *identity.Identity) (*Conn, error) {
	tlsConf, err := clientTLS(id)
	if err != nil {
		return nil, err
	}
	qc, err := quic.DialAddr(ctx, addr, tlsConf, defaultQUICConfig())
	if err != nil {
		return nil, fmt.Errorf("transport: dial %s: %w", addr, err)
	}
	peer, err := clientHandshake(ctx, qc, id)
	if err != nil {
		_ = qc.CloseWithError(1, "handshake failed")
		return nil, err
	}
	peer.Addr = qc.RemoteAddr()
	return &Conn{q: qc, Peer: peer, id: id}, nil
}

// DialWithRetry dials with a small number of attempts.
//
// Retrying is safe because the handshake is idempotent: a half-open connection
// from a previous attempt is simply abandoned. It is not a reconnect layer --
// established sessions are not resumed -- but it removes the most common
// transient failure, a peer that is still starting.
func DialWithRetry(ctx context.Context, addr string, id *identity.Identity, attempts int) (*Conn, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		conn, err := Dial(ctx, addr, id)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(150*(i+1)) * time.Millisecond):
		}
	}
	return nil, lastErr
}

func defaultQUICConfig() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: handshakeTimeout,
		MaxIdleTimeout:       30 * time.Second,
		KeepAlivePeriod:      15 * time.Second,
	}
}
