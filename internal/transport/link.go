package transport

import (
	"context"
	"io"
	"net"
	"time"
)

// Stream is the subset of a QUIC stream, a TLS connection, or a pipe that the
// rest of the system needs.
type Stream interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

// Link is an authenticated connection to a peer, independent of the underlying
// transport.
//
// QUIC links carry many streams and TCP links carry exactly one, so callers
// must not assume they can open an arbitrary number of them.
type Link interface {
	// PeerInfo returns the verified identity of the other side.
	PeerInfo() Peer
	// OpenStream starts a new outbound stream. A single-stream link returns
	// ErrStreamUsed after the first call.
	OpenStream(ctx context.Context) (Stream, error)
	// AcceptStream waits for the peer to start a stream.
	AcceptStream(ctx context.Context) (Stream, error)
	Close() error
	RemoteAddr() net.Addr
	// Mode reports "quic" or "tcp", for logging and for explaining failures.
	Mode() string
}
