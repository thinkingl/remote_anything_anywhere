package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

func openNode(t *testing.T) *node.Node {
	t.Helper()
	root := t.TempDir()
	n, err := node.Open(paths.Layout{
		Instance: paths.DefaultInstance,
		DataRoot: root,
		LockFile: filepath.Join(root, "instance.lock"),
		DBFile:   filepath.Join(root, "raa.db"),
	}, node.Options{CreateIdentity: true})
	if err != nil {
		t.Fatalf("open node: %v", err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

type fixture struct {
	host     *node.Node
	client   *node.Node
	srv      *transport.Server
	agent    *Agent
	shareDir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	host := openNode(t)
	client := openNode(t)

	shareDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(shareDir, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := resource.NewFSList("files", "Share", shareDir, resource.VisibleGranted)
	if err != nil {
		t.Fatal(err)
	}
	reg := resource.NewRegistry()
	if err := reg.Register(res); err != nil {
		t.Fatal(err)
	}

	// Grants reference resources, so the table must mirror what is served.
	if err := host.Store.SyncResources([]store.ResourceRecord{
		{ID: "files", Kind: "fs.list", Visibility: "granted", Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}

	srv, err := transport.Listen("127.0.0.1:0", host.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })

	f := &fixture{host: host, client: client, srv: srv, agent: &Agent{Node: host, Registry: reg}, shareDir: shareDir}

	// The host knows the client as a friend.
	if err := host.Store.UpsertPeer(store.Peer{
		NodeID:    client.ID.ID,
		PublicKey: client.ID.Public,
		Relation:  store.RelationFriend,
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) serve(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			conn, err := f.srv.Accept(ctx)
			if err != nil {
				return
			}
			go f.agent.HandleConn(ctx, conn)
		}
	}()
}

func (f *fixture) call(t *testing.T, resourceID, op, args string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := transport.Dial(ctx, f.srv.Addr().String(), f.client.ID)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	stream, err := conn.QUIC().OpenStreamSync(ctx)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer stream.Close()

	open := &raav1.ResourceOpen{ResourceId: resourceID, Op: op, Args: []byte(args)}
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Resource{Resource: open},
	}); err != nil {
		t.Fatalf("write open: %v", err)
	}
	var reply raav1.ResourceReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if !reply.GetOk() {
		return "", errDenied(reply.GetError())
	}
	var body strings.Builder
	for {
		var frame raav1.ResourceFrame
		if err := wire.ReadFrame(stream, &frame); err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if frame.GetEnd() {
			if msg := frame.GetError(); msg != "" {
				return "", errDenied(msg)
			}
			return body.String(), nil
		}
		body.Write(frame.GetData())
	}
}

type errDenied string

func (e errDenied) Error() string { return string(e) }

func TestFriendWithoutGrantIsDenied(t *testing.T) {
	f := newFixture(t)
	f.serve(t)

	if _, err := f.call(t, "files", "list", `{"path":"."}`); err == nil {
		t.Fatal("call without a grant succeeded")
	}
}

func TestFriendWithGrantCanList(t *testing.T) {
	f := newFixture(t)
	f.serve(t)

	if err := f.host.Store.UpsertGrant(store.Grant{
		PeerID:     f.client.ID.ID,
		ResourceID: "files",
		CreatedBy:  f.host.ID.ID.Raw(),
	}); err != nil {
		t.Fatal(err)
	}

	body, err := f.call(t, "files", "list", `{"path":"."}`)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if want := "hello.txt"; !strings.Contains(body, want) {
		t.Fatalf("body does not contain %q: %s", want, body)
	}
}

func TestExpiredGrantIsDenied(t *testing.T) {
	f := newFixture(t)
	f.serve(t)

	if err := f.host.Store.UpsertGrant(store.Grant{
		PeerID:     f.client.ID.ID,
		ResourceID: "files",
		ExpiresAt:  time.Now().Add(-time.Minute).UnixMicro(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.call(t, "files", "list", `{"path":"."}`); err == nil {
		t.Fatal("call with an expired grant succeeded")
	}
}

func TestClusterMemberIsAllowedWithoutGrant(t *testing.T) {
	f := newFixture(t)
	// Promote the client to a cluster member.
	if err := f.host.Store.UpsertPeer(store.Peer{
		NodeID:    f.client.ID.ID,
		PublicKey: f.client.ID.Public,
		Relation:  store.RelationCluster,
	}); err != nil {
		t.Fatal(err)
	}
	f.serve(t)

	if _, err := f.call(t, "files", "list", `{"path":"."}`); err != nil {
		t.Fatalf("cluster member was denied: %v", err)
	}
}

func TestUnknownPeerIsDenied(t *testing.T) {
	f := newFixture(t)
	// Forget the client.
	if err := f.host.Store.DeletePeer(f.client.ID.ID); err != nil {
		t.Fatal(err)
	}
	f.serve(t)

	if _, err := f.call(t, "files", "list", `{"path":"."}`); err == nil {
		t.Fatal("unknown peer was served")
	}
}
