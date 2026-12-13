package peer

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

type stubStream struct {
	in  *bytes.Reader
	out bytes.Buffer
}

func (s *stubStream) Read(p []byte) (int, error)  { return s.in.Read(p) }
func (s *stubStream) Write(p []byte) (int, error) { return s.out.Write(p) }
func (s *stubStream) Close() error                { return nil }
func (s *stubStream) SetDeadline(time.Time) error { return nil }

type stubLink struct {
	name    string
	id      identity.NodeID
	openErr error
	reply   []byte
	opens   *[]string
}

func (l *stubLink) PeerInfo() transport.Peer { return transport.Peer{NodeID: l.id} }
func (l *stubLink) OpenStream(context.Context) (transport.Stream, error) {
	if l.opens != nil {
		*l.opens = append(*l.opens, l.name)
	}
	if l.openErr != nil {
		return nil, l.openErr
	}
	return &stubStream{in: bytes.NewReader(l.reply)}, nil
}
func (l *stubLink) AcceptStream(context.Context) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (l *stubLink) Close() error         { return nil }
func (l *stubLink) RemoteAddr() net.Addr { return &net.TCPAddr{} }
func (l *stubLink) Mode() string         { return "quic" }

func frameInfo(t *testing.T, node, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := wire.WriteFrame(&buf, &raav1.InfoReply{NodeId: node, Version: version}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func frameManage(t *testing.T, ok bool, detail string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := wire.WriteFrame(&buf, &raav1.ManageReply{Ok: ok, Detail: detail}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInfoFallsBackToAnotherLink(t *testing.T) {
	var opens []string
	id := identity.NodeID("ABCDEFGHIJKLMNOP")
	bad := &stubLink{name: "bad", id: id, openErr: errors.New("closed"), opens: &opens}
	good := &stubLink{name: "good", id: id, reply: frameInfo(t, id.Raw(), "1.0"), opens: &opens}

	p := New(id, "", func(identity.NodeID) []transport.Link { return []transport.Link{bad, good} }, nil)
	info, err := p.Info(context.Background())
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.GetVersion() != "1.0" {
		t.Fatalf("version = %q", info.GetVersion())
	}
	if len(opens) != 2 || opens[0] != "bad" || opens[1] != "good" {
		t.Fatalf("opens = %v, want [bad good]", opens)
	}
}

func TestPreferredLinkIsTriedFirst(t *testing.T) {
	var opens []string
	id := identity.NodeID("ABCDEFGHIJKLMNOP")
	bad := &stubLink{name: "bad", id: id, openErr: errors.New("closed"), opens: &opens}
	good := &stubLink{name: "good", id: id, reply: frameInfo(t, id.Raw(), "1.0"), opens: &opens}
	p := New(id, "", func(identity.NodeID) []transport.Link { return []transport.Link{bad, good} }, nil)

	if _, err := p.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	opens = nil
	if _, err := p.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The link that worked last time is tried before the one that failed.
	if len(opens) == 0 || opens[0] != "good" {
		t.Fatalf("second call opened %v first, want good", opens)
	}
}

func TestUpgradeReturnsDetail(t *testing.T) {
	id := identity.NodeID("ABCDEFGHIJKLMNOP")
	link := &stubLink{id: id, reply: frameManage(t, true, "installed")}
	p := New(id, "", func(identity.NodeID) []transport.Link { return []transport.Link{link} }, nil)

	detail, err := p.Upgrade(context.Background(), []byte("binary"), "2.0")
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if detail != "installed" {
		t.Fatalf("detail = %q", detail)
	}
}

// Once the request is written, a failure must not be retried on another link:
// the peer may have executed it already.
func TestFailureAfterWriteIsNotRetried(t *testing.T) {
	var opens []string
	id := identity.NodeID("ABCDEFGHIJKLMNOP")
	// The stream has no reply bytes, so reading fails after the write.
	failing := &stubLink{name: "wrote-then-broke", id: id, opens: &opens}
	backup := &stubLink{name: "backup", id: id, reply: frameInfo(t, id.Raw(), "1.0"), opens: &opens}
	p := New(id, "", func(identity.NodeID) []transport.Link { return []transport.Link{failing, backup} }, nil)

	if _, err := p.Info(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if len(opens) != 1 {
		t.Fatalf("opens = %v, want only the first link", opens)
	}
}

func TestDialFallbackWhenNoLinks(t *testing.T) {
	id := identity.NodeID("ABCDEFGHIJKLMNOP")
	link := &stubLink{id: id, reply: frameInfo(t, id.Raw(), "3.0")}
	p := New(id, "", func(identity.NodeID) []transport.Link { return nil },
		func(context.Context) (transport.Link, error) { return link, nil })

	info, err := p.Info(context.Background())
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.GetVersion() != "3.0" {
		t.Fatalf("version = %q", info.GetVersion())
	}
}
