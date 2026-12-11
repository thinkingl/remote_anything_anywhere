package transport

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Mode selects which transport to use.
type Mode string

const (
	// ModeQUIC is the default: multiplexed, fast, and useless where UDP is
	// blocked.
	ModeQUIC Mode = "quic"
	// ModeTCP is the fallback for networks that proxy or drop UDP.
	ModeTCP Mode = "tcp"
	// ModeAuto tries QUIC first and falls back to TCP.
	ModeAuto Mode = "auto"
)

// ErrStreamUsed is returned when a single-stream link is asked for another
// stream. A TCP link carries exactly one.
var ErrStreamUsed = errors.New("transport: this link carries a single stream")

// Peer is a node whose identity has been verified on this connection.
type Peer struct {
	NodeID    identity.NodeID
	PublicKey ed25519.PublicKey
	Features  []string
	Addr      net.Addr
}

// Conn is an authenticated QUIC connection.
type Conn struct {
	q    *quic.Conn
	Peer Peer
	id   *identity.Identity
}

// PeerInfo implements Link.
func (c *Conn) PeerInfo() Peer { return c.Peer }

// OpenStream implements Link.
func (c *Conn) OpenStream(ctx context.Context) (Stream, error) { return c.q.OpenStreamSync(ctx) }

// AcceptStream implements Link.
func (c *Conn) AcceptStream(ctx context.Context) (Stream, error) { return c.q.AcceptStream(ctx) }

// Mode implements Link.
func (c *Conn) Mode() string { return string(ModeQUIC) }

// QUIC exposes the underlying connection for callers that need datagrams.
func (c *Conn) QUIC() *quic.Conn { return c.q }

// Close tears the connection down.
func (c *Conn) Close() error { return c.q.CloseWithError(0, "") }

// LocalAddr reports the local endpoint.
func (c *Conn) LocalAddr() net.Addr { return c.q.LocalAddr() }

// RemoteAddr reports the peer endpoint.
func (c *Conn) RemoteAddr() net.Addr { return c.q.RemoteAddr() }

// Server accepts inbound QUIC node connections.
type Server struct {
	ln *quic.Listener
	id *identity.Identity

	// OnReject observes handshakes that failed. It must not log peer-supplied
	// data at info level: those are attacker-controlled strings.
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
func (s *Server) Accept(ctx context.Context) (Link, error) {
	for {
		qc, err := s.ln.Accept(ctx)
		if err != nil {
			return nil, err
		}
		peerPub, err := peerKey(qc.ConnectionState().TLS)
		if err != nil {
			_ = qc.CloseWithError(1, "no identity")
			s.reject(err)
			continue
		}
		stream, err := qc.AcceptStream(ctx)
		if err != nil {
			_ = qc.CloseWithError(1, "no control stream")
			s.reject(err)
			continue
		}
		peer, err := serverHandshake(stream, peerPub, s.id)
		_ = stream.Close()
		if err != nil {
			_ = qc.CloseWithError(1, "handshake failed")
			s.reject(err)
			continue
		}
		peer.Addr = qc.RemoteAddr()
		return &Conn{q: qc, Peer: peer, id: s.id}, nil
	}
}

func (s *Server) reject(err error) {
	if s.OnReject != nil {
		s.OnReject(err)
	}
}

// Dial connects over QUIC and completes the identity handshake.
//
// 0-RTT is deliberately not used: it would reuse a previous session key and
// give up forward secrecy for the first flight (design decision A19).
func Dial(ctx context.Context, addr string, id *identity.Identity) (Link, error) {
	tlsConf, err := clientTLS(id)
	if err != nil {
		return nil, err
	}
	qc, err := quic.DialAddr(ctx, addr, tlsConf, defaultQUICConfig())
	if err != nil {
		return nil, fmt.Errorf("transport: dial %s: %w", addr, err)
	}
	peerPub, err := peerKey(qc.ConnectionState().TLS)
	if err != nil {
		_ = qc.CloseWithError(1, "no identity")
		return nil, err
	}
	stream, err := qc.OpenStreamSync(ctx)
	if err != nil {
		_ = qc.CloseWithError(1, "no control stream")
		return nil, fmt.Errorf("transport: open control stream: %w", err)
	}
	peer, err := clientHandshake(stream, peerPub, id)
	_ = stream.Close()
	if err != nil {
		_ = qc.CloseWithError(1, "handshake failed")
		return nil, err
	}
	peer.Addr = qc.RemoteAddr()
	return &Conn{q: qc, Peer: peer, id: id}, nil
}

// DialMode connects using the requested transport.
//
// Auto tries QUIC with a short deadline before falling back to TCP: a network
// that silently drops UDP makes QUIC hang until its own handshake timeout,
// which is far too long to wait before trying the transport that works.
func DialMode(ctx context.Context, addr string, id *identity.Identity, mode Mode) (Link, error) {
	switch mode {
	case ModeTCP:
		return DialTCP(ctx, addr, id)
	case ModeAuto:
		quick, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if link, err := Dial(quick, addr, id); err == nil {
			return link, nil
		}
		return DialTCP(ctx, addr, id)
	default:
		return Dial(ctx, addr, id)
	}
}

// DialWithRetry dials with a small number of attempts.
//
// Retrying is safe because the handshake is idempotent: a half-open connection
// from a previous attempt is simply abandoned. It is not a reconnect layer --
// established sessions are not resumed -- but it removes the most common
// transient failure, a peer that is still starting.
func DialWithRetry(ctx context.Context, addr string, id *identity.Identity, attempts int) (Link, error) {
	return DialWithRetryMode(ctx, addr, id, ModeAuto, attempts)
}

// DialWithRetryMode is DialWithRetry with an explicit transport.
func DialWithRetryMode(ctx context.Context, addr string, id *identity.Identity, mode Mode, attempts int) (Link, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		link, err := DialMode(ctx, addr, id, mode)
		if err == nil {
			return link, nil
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
