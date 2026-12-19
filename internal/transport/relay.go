package transport

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// maxRelayPacket bounds one relayed datagram. QUIC packets are at most ~1500
// bytes on any sane path; the limit also stops a peer from making us allocate
// arbitrary buffers.
const maxRelayPacket = 2000

// relayAddr is the synthetic address of a peer reached through a relay.
type relayAddr string

func (a relayAddr) Network() string { return "relay" }
func (a relayAddr) String() string  { return string(a) }

// relayPacketConn presents a byte stream to quic-go as a packet connection.
//
// The relay forwards opaque bytes; framing them keeps datagram boundaries
// intact, which is what a PacketConn promises.
type relayPacketConn struct {
	stream Stream
	peer   net.Addr

	// quic-go may write from several goroutines; the stream is not safe for
	// concurrent writes, so frames must be serialised.
	writeMu sync.Mutex
}

func newRelayPacketConn(stream Stream, peer net.Addr) *relayPacketConn {
	return &relayPacketConn{stream: stream, peer: peer}
}

func (c *relayPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.stream, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	if n > maxRelayPacket {
		return 0, nil, fmt.Errorf("transport: relayed packet of %d bytes exceeds the limit", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.stream, buf); err != nil {
		return 0, nil, err
	}
	if n > len(p) {
		n = len(p) // truncate rather than lie about the size
	}
	copy(p, buf[:n])
	return n, c.peer, nil
}

func (c *relayPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	if len(p) > maxRelayPacket {
		return 0, fmt.Errorf("transport: packet of %d bytes exceeds the relay limit", len(p))
	}
	var hdr [2]byte
	binary.BigEndian.PutUint16(hdr[:], uint16(len(p)))

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stream.Write(hdr[:]); err != nil {
		return 0, err
	}
	if _, err := c.stream.Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *relayPacketConn) Close() error                       { return c.stream.Close() }
func (c *relayPacketConn) LocalAddr() net.Addr                { return relayAddr("relay-local") }
func (c *relayPacketConn) SetDeadline(t time.Time) error      { return c.stream.SetDeadline(t) }
func (c *relayPacketConn) SetReadDeadline(t time.Time) error  { return c.stream.SetDeadline(t) }
func (c *relayPacketConn) SetWriteDeadline(t time.Time) error { return c.stream.SetDeadline(t) }

// relayLink owns the outer connection and the inner transport it carries.
type relayLink struct {
	*Conn
	outer Link
	tr    *quic.Transport
	pc    *relayPacketConn
}

// Close releases the inner connection, its transport, and the outer link.
func (l *relayLink) Close() error {
	var errs []error
	if l.Conn != nil {
		errs = append(errs, l.Conn.q.CloseWithError(0, ""))
	}
	errs = append(errs, l.tr.Close())
	errs = append(errs, l.pc.Close())
	errs = append(errs, l.outer.Close())
	return errors.Join(errs...)
}

// Mode reports the path type.
func (l *relayLink) Mode() string { return "relay" }

// DialRelay establishes an end-to-end QUIC connection to peer through relayAddr.
//
// Both peers call this. They open a stream to the relay, the relay pairs the
// two streams, and the QUIC handshake runs over the bytes in between. The
// lower node id dials and the higher one listens, so neither side has to
// negotiate who does what.
func DialRelay(ctx context.Context, relayAddress string, id *identity.Identity, peer identity.NodeID) (Link, error) {
	return dialRelay(ctx, relayAddress, id, peer, false)
}

// DialRelayWaiting opens a standby stream: it sits at the relay until a
// request from the peer arrives and pairs with it. A node pre-opens these so
// a request never finds the relay with nobody waiting.
func DialRelayWaiting(ctx context.Context, relayAddress string, id *identity.Identity, peer identity.NodeID) (Link, error) {
	return dialRelay(ctx, relayAddress, id, peer, true)
}

func dialRelay(ctx context.Context, relayAddress string, id *identity.Identity, peer identity.NodeID, waiting bool) (Link, error) {
	outer, err := Dial(ctx, relayAddress, id)
	if err != nil {
		return nil, fmt.Errorf("transport: reach relay %s: %w", relayAddress, err)
	}
	cleanup := func() { outer.Close() }

	stream, err := outer.OpenStream(ctx)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("transport: open relay stream: %w", err)
	}
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Relay{Relay: &raav1.RelayOpen{PeerId: peer.Raw(), Waiting: waiting}},
	}); err != nil {
		stream.Close()
		cleanup()
		return nil, fmt.Errorf("transport: register relay stream: %w", err)
	}

	pc := newRelayPacketConn(stream, relayAddr(peer.Raw()))
	tr := &quic.Transport{Conn: pc}

	var qc *quic.Conn
	if id.ID.Raw() < peer.Raw() {
		// Give the listener on the other side a moment to come up: its relay
		// stream exists, but its inner listener may not yet.
		select {
		case <-ctx.Done():
			tr.Close()
			stream.Close()
			cleanup()
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		qc, err = tr.Dial(ctx, relayAddr(peer.Raw()), mustClientTLS(id), relayQUICConfig())
	} else {
		var ln *quic.Listener
		ln, err = tr.Listen(mustServerTLS(id), relayQUICConfig())
		if err == nil {
			qc, err = ln.Accept(ctx)
			_ = ln
		}
	}
	if err != nil {
		tr.Close()
		stream.Close()
		cleanup()
		return nil, fmt.Errorf("transport: relay handshake: %w", err)
	}

	peerPub, err := peerKey(qc.ConnectionState().TLS)
	if err != nil {
		qc.CloseWithError(1, "no identity")
		tr.Close()
		stream.Close()
		cleanup()
		return nil, err
	}

	var handshakeErr error
	var p Peer
	if id.ID.Raw() < peer.Raw() {
		var hs Stream
		hs, handshakeErr = qc.OpenStreamSync(ctx)
		if handshakeErr == nil {
			p, handshakeErr = clientHandshake(hs, peerPub, id)
			_ = hs.Close()
		}
	} else {
		var hs Stream
		hs, handshakeErr = qc.AcceptStream(ctx)
		if handshakeErr == nil {
			p, handshakeErr = serverHandshake(hs, peerPub, id)
			_ = hs.Close()
		}
	}
	if handshakeErr != nil {
		qc.CloseWithError(1, "handshake failed")
		tr.Close()
		stream.Close()
		cleanup()
		return nil, handshakeErr
	}

	if p.NodeID != peer {
		qc.CloseWithError(1, "wrong peer")
		tr.Close()
		stream.Close()
		cleanup()
		return nil, fmt.Errorf("transport: relayed peer is %s, want %s", p.NodeID, peer)
	}
	p.Addr = relayAddr(peer.Raw())

	return &relayLink{
		Conn:  &Conn{q: qc, Peer: p, id: id},
		outer: outer,
		tr:    tr,
		pc:    pc,
	}, nil
}

// relayQUICConfig is the inner transport's config. Pre-opened streams wait
// for a partner at the relay, so the handshake must survive longer than the
// hub's pair wait; the ordinary handshake timeout would abandon the stream
// while it is still waiting.
func relayQUICConfig() *quic.Config {
	cfg := defaultQUICConfig()
	cfg.HandshakeIdleTimeout = 60 * time.Second
	return cfg
}

// mustServerTLS mirrors mustClientTLS.
func mustServerTLS(id *identity.Identity) *tls.Config {
	cfg, err := serverTLS(id)
	if err != nil {
		panic(err)
	}
	return cfg
}

// mustClientTLS and mustServerTLS exist because the TLS configs are built from
// an identity that is already validated by the caller; an error here is a
// programming fault rather than a runtime condition.
func mustClientTLS(id *identity.Identity) *tls.Config {
	cfg, err := clientTLS(id)
	if err != nil {
		panic(err)
	}
	return cfg
}
