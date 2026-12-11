package policy

import (
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

func peerWith(t *testing.T, relation store.Relation) store.Peer {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return store.Peer{NodeID: id.ID, PublicKey: id.Public, Relation: relation}
}

func TestClusterMembersAreAllowedWithoutGrants(t *testing.T) {
	p := peerWith(t, store.RelationCluster)
	if d := Check(p, "files", store.Grant{}, false, time.Now()); !d.Allowed {
		t.Fatalf("cluster member denied: %s", d.Reason)
	}
}

func TestFriendsNeedAGrant(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	if d := Check(p, "files", store.Grant{}, false, time.Now()); d.Allowed || d.Reason != DeniedNoGrant {
		t.Fatalf("friend without a grant: %+v", d)
	}
}

func TestFriendsAreAllowedWithAMatchingGrant(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	g := store.Grant{PeerID: p.NodeID, ResourceID: "files"}
	if d := Check(p, "files", g, true, time.Now()); !d.Allowed {
		t.Fatalf("friend with a grant denied: %s", d.Reason)
	}
}

func TestGrantForAnotherResourceDoesNotCount(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	g := store.Grant{PeerID: p.NodeID, ResourceID: "other"}
	if d := Check(p, "files", g, true, time.Now()); d.Allowed {
		t.Fatal("a grant for another resource was accepted")
	}
}

func TestGrantForAnotherPeerDoesNotCount(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	other := peerWith(t, store.RelationFriend)
	g := store.Grant{PeerID: other.NodeID, ResourceID: "files"}
	if d := Check(p, "files", g, true, time.Now()); d.Allowed {
		t.Fatal("a grant issued to another peer was accepted")
	}
}

func TestExpiredGrantIsDenied(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	now := time.Now()
	g := store.Grant{
		PeerID:     p.NodeID,
		ResourceID: "files",
		ExpiresAt:  now.Add(-time.Minute).UnixMicro(),
	}
	d := Check(p, "files", g, true, now)
	if d.Allowed || d.Reason != DeniedExpired {
		t.Fatalf("expired grant: %+v", d)
	}
}

func TestUnexpiringGrantIsAllowed(t *testing.T) {
	p := peerWith(t, store.RelationFriend)
	g := store.Grant{PeerID: p.NodeID, ResourceID: "files", ExpiresAt: 0}
	if d := Check(p, "files", g, true, time.Now()); !d.Allowed {
		t.Fatalf("grant without expiry denied: %s", d.Reason)
	}
}

func TestUnknownRelationIsDenied(t *testing.T) {
	p := peerWith(t, store.Relation("stranger"))
	if d := Check(p, "files", store.Grant{}, true, time.Now()); d.Allowed {
		t.Fatal("an unknown relation was allowed")
	}
}
