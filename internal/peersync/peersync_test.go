package peersync

import (
	"path/filepath"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "raa.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestRecordMembersInsertsUnknownPeers is the regression test for a wrapped
// error comparison: the store returns ErrNotFound wrapped, so a plain != check
// turned "this member is new" into a storage failure and broke membership sync.
func TestRecordMembersInsertsUnknownPeers(t *testing.T) {
	st := openStore(t)
	self, _ := identity.Generate()
	other, _ := identity.Generate()
	third, _ := identity.Generate()

	members := cluster.Members{
		self.ID.Raw():  self.Public,
		other.ID.Raw(): other.Public,
		third.ID.Raw(): third.Public,
	}

	if err := RecordMembers(st, "CLUSTER1", members, self.ID); err != nil {
		t.Fatalf("RecordMembers: %v", err)
	}

	peers, err := st.ListPeers()
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 2 {
		t.Fatalf("got %d peers, want 2 (self excluded)", len(peers))
	}
	for _, p := range peers {
		if p.Relation != store.RelationCluster {
			t.Fatalf("peer %s has relation %q", p.NodeID, p.Relation)
		}
		if p.ClusterID != "CLUSTER1" {
			t.Fatalf("peer %s has cluster %q", p.NodeID, p.ClusterID)
		}
	}
}

func TestRecordMembersPreservesAlias(t *testing.T) {
	st := openStore(t)
	self, _ := identity.Generate()
	other, _ := identity.Generate()

	if err := st.UpsertPeer(store.Peer{
		NodeID:    other.ID,
		PublicKey: other.Public,
		Alias:     "workshop pi",
		Relation:  store.RelationFriend,
	}); err != nil {
		t.Fatal(err)
	}

	members := cluster.Members{
		self.ID.Raw():  self.Public,
		other.ID.Raw(): other.Public,
	}
	if err := RecordMembers(st, "CLUSTER2", members, self.ID); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetPeer(other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Alias != "workshop pi" {
		t.Fatalf("alias was lost: %q", got.Alias)
	}
	if got.Relation != store.RelationCluster {
		t.Fatalf("relation = %q, want cluster", got.Relation)
	}
}
