package agent

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

type stubLink struct {
	peer identity.NodeID
	tag  string
}

func (s *stubLink) PeerInfo() transport.Peer { return transport.Peer{NodeID: s.peer} }
func (s *stubLink) OpenStream(context.Context) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (s *stubLink) AcceptStream(context.Context) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (s *stubLink) Close() error         { return nil }
func (s *stubLink) RemoteAddr() net.Addr { return &net.TCPAddr{} }
func (s *stubLink) Mode() string         { return "quic" }

// A short-lived connection closing must not remove the long-lived one. This is
// the regression the single-slot registry caused: the keepalive was registered,
// a push replaced it, the push closed, and the node looked offline while it was
// still connected.
func TestShortLinkDoesNotEvictLongLink(t *testing.T) {
	peer := identity.NodeID("ABCDEFGHIJKLMNOP")
	long := &stubLink{peer: peer, tag: "long"}
	short := &stubLink{peer: peer, tag: "short"}

	a := &Agent{}
	a.rememberLink(peer.Raw(), long)
	a.rememberLink(peer.Raw(), short)

	if got := len(a.Candidates(peer)); got != 2 {
		t.Fatalf("candidates = %d, want 2", got)
	}

	// The push finishes.
	a.forgetLink(peer.Raw(), short)
	cands := a.Candidates(peer)
	if len(cands) != 1 {
		t.Fatalf("candidates after short close = %d, want 1", len(cands))
	}
	if cands[0] != transport.Link(long) {
		t.Fatal("the surviving link is not the long-lived one")
	}

	// Only when the long link goes does the peer leave the registry.
	a.forgetLink(peer.Raw(), long)
	if got := len(a.Candidates(peer)); got != 0 {
		t.Fatalf("candidates after long close = %d, want 0", got)
	}
}

func TestRememberIsIdempotent(t *testing.T) {
	peer := identity.NodeID("ABCDEFGHIJKLMNOP")
	link := &stubLink{peer: peer}
	a := &Agent{}
	a.rememberLink(peer.Raw(), link)
	a.rememberLink(peer.Raw(), link)
	if got := len(a.Candidates(peer)); got != 1 {
		t.Fatalf("candidates = %d, want 1", got)
	}
}
