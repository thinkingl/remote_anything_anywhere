package transport

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/quic-go/quic-go"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Endpoint owns one UDP socket and every QUIC connection that uses it.
//
// Sharing the socket is what makes hole punching possible: a NAT mapping is
// tied to a local port, so the connection used to learn our external address
// and the connection we punch through must come from the same socket. Dialing
// with an internally-created socket would produce a different mapping and the
// punch would fail.
type Endpoint struct {
	pc net.PacketConn
	tr *quic.Transport
	id *identity.Identity
}

// NewEndpoint binds addr ("host:port", ":0" for ephemeral).
func NewEndpoint(addr string, id *identity.Identity) (*Endpoint, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve %s: %w", addr, err)
	}
	pc, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("transport: bind %s: %w", addr, err)
	}
	return &Endpoint{
		pc: pc,
		tr: &quic.Transport{Conn: pc},
		id: id,
	}, nil
}

// Addr reports the bound address, resolving :0.
func (e *Endpoint) Addr() net.Addr { return e.pc.LocalAddr() }

// Listen starts accepting QUIC connections on the shared socket.
func (e *Endpoint) Listen() (*Server, error) {
	tlsConf, err := serverTLS(e.id)
	if err != nil {
		return nil, err
	}
	ln, err := e.tr.Listen(tlsConf, defaultQUICConfig())
	if err != nil {
		return nil, fmt.Errorf("transport: listen: %w", err)
	}
	return &Server{ln: ln, id: e.id}, nil
}

// Dial connects to addr from the shared socket.
func (e *Endpoint) Dial(ctx context.Context, addr string, id *identity.Identity) (*Conn, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve %s: %w", addr, err)
	}
	tlsConf, err := clientTLS(id)
	if err != nil {
		return nil, err
	}
	qc, err := e.tr.Dial(ctx, udpAddr, tlsConf, defaultQUICConfig())
	if err != nil {
		return nil, fmt.Errorf("transport: dial %s: %w", addr, err)
	}
	peer, err := identityHandshakeClient(ctx, qc, id)
	if err != nil {
		_ = qc.CloseWithError(1, "handshake failed")
		return nil, err
	}
	return &Conn{q: qc, Peer: peer, id: id}, nil
}

// Close closes the transport and its socket.
func (e *Endpoint) Close() error {
	err := e.tr.Close()
	if pcErr := e.pc.Close(); pcErr != nil && !errors.Is(pcErr, net.ErrClosed) {
		err = errors.Join(err, pcErr)
	}
	return err
}

// identityHandshakeClient runs the Hello exchange on a fresh QUIC connection.
func identityHandshakeClient(ctx context.Context, qc *quic.Conn, id *identity.Identity) (Peer, error) {
	peerPub, err := peerKey(qc.ConnectionState().TLS)
	if err != nil {
		return Peer{}, err
	}
	stream, err := qc.OpenStreamSync(ctx)
	if err != nil {
		return Peer{}, fmt.Errorf("transport: open control stream: %w", err)
	}
	peer, err := clientHandshake(stream, peerPub, id)
	_ = stream.Close()
	if err != nil {
		return Peer{}, err
	}
	peer.Addr = qc.RemoteAddr()
	return peer, nil
}
