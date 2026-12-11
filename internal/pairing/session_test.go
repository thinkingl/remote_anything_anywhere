package pairing

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// harness is two nodes with storage, plus a listener for the inviter.
type harness struct {
	inviter *node.Node
	joiner  *node.Node
	srv     *transport.Server
	invite  *Invite
	code    string
}

func newHarness(t *testing.T) *harness {
	return newHarnessKind(t, KindFriend)
}

func newHarnessKind(t *testing.T, kind Kind) *harness {
	t.Helper()

	open := func() *node.Node {
		root := t.TempDir()
		layout := paths.Layout{
			Instance: paths.DefaultInstance,
			DataRoot: root,
			LockFile: root + "/instance.lock",
			DBFile:   root + "/raa.db",
		}
		n, err := node.Open(layout, node.Options{CreateIdentity: true})
		if err != nil {
			t.Fatalf("open node: %v", err)
		}
		t.Cleanup(func() { n.Close() })
		return n
	}

	inviter := open()
	joiner := open()

	srv, err := transport.Listen("127.0.0.1:0", inviter.ID)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	clusterID := ""
	if kind == KindCluster {
		clusterID = inviter.ClusterID
	}
	inv, err := NewInvite(inviter.ID, []string{srv.Addr().String()}, kind, clusterID, 30*time.Minute, time.Now())
	if err != nil {
		t.Fatalf("NewInvite: %v", err)
	}
	code, err := inv.String()
	if err != nil {
		t.Fatalf("encode invite: %v", err)
	}
	return &harness{inviter: inviter, joiner: joiner, srv: srv, invite: inv, code: code}
}

func TestPairingEstablishesMutualTrust(t *testing.T) {
	h := newHarness(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	type accepted struct {
		res Result
		err error
	}
	done := make(chan accepted, 1)
	go func() {
		res, err := Accept(ctx, Config{
			ID:    h.inviter.ID,
			Store: h.inviter.Store,
			Confirm: func(string) (bool, error) {
				return true, nil
			},
		}, h.srv, h.invite)
		done <- accepted{res, err}
	}()

	joinRes, err := Join(ctx, Config{
		ID:    h.joiner.ID,
		Store: h.joiner.Store,
		Confirm: func(string) (bool, error) {
			return true, nil
		},
	}, h.code)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}

	acceptRes := <-done
	if acceptRes.err != nil {
		t.Fatalf("Accept: %v", acceptRes.err)
	}

	if joinRes.SAS != acceptRes.res.SAS {
		t.Fatalf("SAS differs: joiner %q, inviter %q", joinRes.SAS, acceptRes.res.SAS)
	}
	if len(joinRes.SAS) != 7 {
		t.Fatalf("SAS %q is not in the expected format", joinRes.SAS)
	}

	// Each side must have stored the other as a friend.
	if _, err := h.joiner.Store.GetPeer(h.inviter.ID.ID); err != nil {
		t.Fatalf("joiner did not record the inviter: %v", err)
	}
	got, err := h.inviter.Store.GetPeer(h.joiner.ID.ID)
	if err != nil {
		t.Fatalf("inviter did not record the joiner: %v", err)
	}
	if got.Relation != storeRelationFriend {
		t.Fatalf("relation = %q", got.Relation)
	}

	for name, n := range map[string]*node.Node{"inviter": h.inviter, "joiner": h.joiner} {
		entries, err := n.Store.ListAudit(10)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 || entries[0].Action != "peer.pair" {
			t.Fatalf("%s audit = %+v", name, entries)
		}
	}
}

const storeRelationFriend = "friend"

func TestPairingDeclinedByEitherSide(t *testing.T) {
	for _, side := range []string{"joiner", "inviter"} {
		t.Run(side, func(t *testing.T) {
			h := newHarness(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			yes := func(string) (bool, error) { return true, nil }
			no := func(string) (bool, error) { return false, nil }
			inviterConfirm, joinerConfirm := yes, yes
			if side == "inviter" {
				inviterConfirm = no
			} else {
				joinerConfirm = no
			}

			done := make(chan error, 1)
			go func() {
				_, err := Accept(ctx, Config{ID: h.inviter.ID, Store: h.inviter.Store, Confirm: inviterConfirm}, h.srv, h.invite)
				done <- err
			}()

			_, err := Join(ctx, Config{ID: h.joiner.ID, Store: h.joiner.Store, Confirm: joinerConfirm}, h.code)
			if !errors.Is(err, ErrDeclined) {
				t.Fatalf("Join: got %v, want ErrDeclined", err)
			}
			if err := <-done; !errors.Is(err, ErrDeclined) {
				t.Fatalf("Accept: got %v, want ErrDeclined", err)
			}

			// A declined pairing must leave no trace of trust.
			if _, err := h.inviter.Store.GetPeer(h.joiner.ID.ID); err == nil {
				t.Fatal("inviter recorded a peer after declining")
			}
			if _, err := h.joiner.Store.GetPeer(h.inviter.ID.ID); err == nil {
				t.Fatal("joiner recorded a peer after declining")
			}
		})
	}
}

func TestExpiredInviteIsRejected(t *testing.T) {
	h := newHarness(t)
	// Mint an invite that is already expired.
	expired, err := NewInvite(h.inviter.ID, []string{"127.0.0.1:1"}, KindFriend, "", time.Second, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	code, _ := expired.String()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = Join(ctx, Config{ID: h.joiner.ID, Store: h.joiner.Store, Confirm: func(string) (bool, error) { return true, nil }}, code)
	if err == nil {
		t.Fatal("expired invite was accepted")
	}
}

func TestInviteFromThisNodeIsRefused(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Join(ctx, Config{ID: h.inviter.ID, Store: h.inviter.Store, Confirm: func(string) (bool, error) { return true, nil }}, h.code)
	if err == nil {
		t.Fatal("a node accepted its own invite")
	}
}

func TestInviteRoundTrip(t *testing.T) {
	id, _ := identity.Generate()
	inv, err := NewInvite(id, []string{"127.0.0.1:7420", "[::1]:7420"}, KindFriend, "", time.Minute, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	code, err := inv.String()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseInvite(code)
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	if got.NodeID != id.ID {
		t.Fatalf("node id = %s", got.NodeID)
	}
	if len(got.Addresses) != 2 || got.Addresses[1] != "[::1]:7420" {
		t.Fatalf("addresses = %v", got.Addresses)
	}
	if got.ExpiresAt.Unix() != 1_700_000_060 {
		t.Fatalf("expiry = %v", got.ExpiresAt)
	}
}

func TestParseInviteRejectsTamperedText(t *testing.T) {
	id, _ := identity.Generate()
	inv, _ := NewInvite(id, []string{"127.0.0.1:7420"}, KindFriend, "", time.Minute, time.Now())
	code, _ := inv.String()

	// Flip a character in the middle of the payload.
	raw := []rune(code)
	for i := len(raw) / 2; i < len(raw); i++ {
		if raw[i] != '-' {
			if raw[i] == 'A' {
				raw[i] = 'B'
			} else {
				raw[i] = 'A'
			}
			break
		}
	}
	if _, err := ParseInvite(string(raw)); err == nil {
		t.Fatal("a tampered invite still parsed")
	}
}

func TestSASDependsOnNonce(t *testing.T) {
	a, _ := identity.Generate()
	b, _ := identity.Generate()
	n1 := make([]byte, nonceSize)
	n2 := make([]byte, nonceSize)
	n2[0] = 1

	if SAS(n1, a.ID, a.Public, b.ID, b.Public) == SAS(n2, a.ID, a.Public, b.ID, b.Public) {
		t.Fatal("SAS does not depend on the nonce")
	}
}

func TestClusterPairingAdoptsTheInviterCluster(t *testing.T) {
	h := newHarnessKind(t, KindCluster)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := Accept(ctx, Config{
			ID:    h.inviter.ID,
			Store: h.inviter.Store,
			Confirm: func(string) (bool, error) {
				return true, nil
			},
		}, h.srv, h.invite)
		done <- err
	}()

	if _, err := Join(ctx, Config{
		ID:    h.joiner.ID,
		Store: h.joiner.Store,
		Confirm: func(string) (bool, error) {
			return true, nil
		},
	}, h.code); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Accept: %v", err)
	}

	stored, ok, err := h.joiner.Store.GetState(store.StateClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || stored != h.inviter.ClusterID {
		t.Fatalf("joiner cluster = %q (present=%v), want %q", stored, ok, h.inviter.ClusterID)
	}

	events, err := h.joiner.Store.ListClusterEvents(h.inviter.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("joiner has %d events, want genesis + add", len(events))
	}
	// The joiner must be able to verify the log it adopted.
	if _, err := cluster.Verify(events); err != nil {
		t.Fatalf("adopted log does not verify: %v", err)
	}

	peer, err := h.joiner.Store.GetPeer(h.inviter.ID.ID)
	if err != nil {
		t.Fatal(err)
	}
	if peer.Relation != store.RelationCluster {
		t.Fatalf("relation = %q, want cluster", peer.Relation)
	}
}

func TestPairingOverTCP(t *testing.T) {
	open := func() *node.Node {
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
	inviter := open()
	joiner := open()

	// The transport is the only difference from the QUIC test: same protocol,
	// same handshake, no UDP.
	srv, err := transport.ListenTCP("127.0.0.1:0", inviter.ID)
	if err != nil {
		t.Fatalf("ListenTCP: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	inv, err := NewInvite(inviter.ID, []string{srv.Addr().String()}, KindFriend, "", 30*time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, _ := inv.String()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := Accept(ctx, Config{
			ID: inviter.ID, Store: inviter.Store,
			Confirm: func(string) (bool, error) { return true, nil },
		}, srv, inv)
		done <- err
	}()

	res, err := Join(ctx, Config{
		ID: joiner.ID, Store: joiner.Store, Transport: transport.ModeTCP,
		Confirm: func(string) (bool, error) { return true, nil },
	}, code)
	if err != nil {
		t.Fatalf("Join over TCP: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Accept over TCP: %v", err)
	}
	if res.Peer.NodeID != inviter.ID.ID {
		t.Fatalf("paired with %s", res.Peer.NodeID)
	}
	if _, err := joiner.Store.GetPeer(inviter.ID.ID); err != nil {
		t.Fatalf("joiner did not record the inviter: %v", err)
	}
}
