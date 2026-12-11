package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "raa.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raa.db")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer first.Close()

	second, err := Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer second.Close()
}

func TestPeerRoundTrip(t *testing.T) {
	s := openTestStore(t)
	id, _ := identity.Generate()

	p := Peer{
		NodeID:    id.ID,
		PublicKey: id.Public,
		Alias:     "laptop",
		Relation:  RelationFriend,
		LastAddr:  "127.0.0.1:7420",
	}
	if err := s.UpsertPeer(p); err != nil {
		t.Fatalf("UpsertPeer: %v", err)
	}

	got, err := s.GetPeer(id.ID)
	if err != nil {
		t.Fatalf("GetPeer: %v", err)
	}
	if got.Alias != "laptop" || got.Relation != RelationFriend {
		t.Fatalf("got %+v", got)
	}
	if !got.PublicKey.Equal(id.Public) {
		t.Fatal("public key changed in storage")
	}

	// Update keeps the original creation time but refreshes the rest.
	created := got.CreatedAt
	p.Alias = "renamed"
	p.Relation = RelationCluster
	p.ClusterID = "C1"
	if err := s.UpsertPeer(p); err != nil {
		t.Fatalf("second UpsertPeer: %v", err)
	}
	updated, err := s.GetPeer(id.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CreatedAt != created {
		t.Fatalf("created_at changed: %d -> %d", created, updated.CreatedAt)
	}
	if updated.Alias != "renamed" || updated.Relation != RelationCluster {
		t.Fatalf("update not applied: %+v", updated)
	}
}

func TestGetPeerReportsNotFound(t *testing.T) {
	s := openTestStore(t)
	id, _ := identity.Generate()
	if _, err := s.GetPeer(id.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestListPeersIsOrderedAndComplete(t *testing.T) {
	s := openTestStore(t)
	var ids []identity.NodeID
	for i := 0; i < 3; i++ {
		id, _ := identity.Generate()
		ids = append(ids, id.ID)
		if err := s.UpsertPeer(Peer{NodeID: id.ID, PublicKey: id.Public, Relation: RelationFriend}); err != nil {
			t.Fatal(err)
		}
	}
	peers, err := s.ListPeers()
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != len(ids) {
		t.Fatalf("got %d peers, want %d", len(peers), len(ids))
	}
	for i := 1; i < len(peers); i++ {
		if peers[i-1].NodeID >= peers[i].NodeID {
			t.Fatal("peers are not ordered by node id")
		}
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	s := openTestStore(t)

	entry, err := s.AppendAudit(AuditEntry{
		Actor:  "local",
		Target: "ABCD-EFGH-1234-5678",
		Action: "peer.trust",
		Result: "ok",
	})
	if err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	if entry.ID == 0 {
		t.Fatal("no id assigned")
	}

	if _, err := s.db.Exec(`UPDATE audit SET action = 'tampered' WHERE id = ?`, entry.ID); err == nil {
		t.Fatal("audit row was updated; the trigger did not fire")
	}
	if _, err := s.db.Exec(`DELETE FROM audit WHERE id = ?`, entry.ID); err == nil {
		t.Fatal("audit row was deleted; the trigger did not fire")
	}

	entries, err := s.ListAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "peer.trust" {
		t.Fatalf("audit log = %+v", entries)
	}
}

func TestGenesisEventVerifies(t *testing.T) {
	id, _ := identity.Generate()
	e, err := NewGenesis(id)
	if err != nil {
		t.Fatalf("NewGenesis: %v", err)
	}
	if e.ClusterID == "" {
		t.Fatal("empty cluster id")
	}
	if e.ClusterID == id.ID.Raw() {
		t.Fatal("cluster id equals node id; domain separation is not working")
	}
	if err := VerifyClusterEvent(e); err != nil {
		t.Fatalf("VerifyClusterEvent: %v", err)
	}

	// Tampering with any covered field must invalidate the signature.
	tampered := e
	tampered.Seq = 1
	if err := VerifyClusterEvent(tampered); err == nil {
		t.Fatal("tampered event verified")
	}
}

func TestClusterEventRoundTrip(t *testing.T) {
	s := openTestStore(t)
	id, _ := identity.Generate()
	e, _ := NewGenesis(id)

	if err := s.AppendClusterEvent(e); err != nil {
		t.Fatalf("AppendClusterEvent: %v", err)
	}
	events, err := s.ListClusterEvents(e.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if err := VerifyClusterEvent(events[0]); err != nil {
		t.Fatalf("stored event does not verify: %v", err)
	}

	next, err := s.NextSeq(e.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if next != 1 {
		t.Fatalf("NextSeq = %d, want 1", next)
	}
}
