package cluster

import (
	"errors"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

func genesis(t *testing.T) (*identity.Identity, store.ClusterEvent) {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	e, err := store.NewGenesis(id)
	if err != nil {
		t.Fatal(err)
	}
	return id, e
}

func TestGenesisAloneIsValid(t *testing.T) {
	id, g := genesis(t)
	members, err := Verify([]store.ClusterEvent{g})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !members.IsMember(id.ID.Raw()) {
		t.Fatal("founder is not a member")
	}
	if len(members) != 1 {
		t.Fatalf("got %d members, want 1", len(members))
	}
}

func TestAddExtendsMembership(t *testing.T) {
	founder, g := genesis(t)
	other, _ := identity.Generate()

	add, err := store.NewAddEvent(founder, g.ClusterID, 1, other.ID.Raw(), other.Public)
	if err != nil {
		t.Fatal(err)
	}

	members, err := Verify([]store.ClusterEvent{g, add})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !members.IsMember(other.ID.Raw()) {
		t.Fatal("added node is not a member")
	}
	if len(members) != 2 {
		t.Fatalf("got %d members, want 2", len(members))
	}
}

func TestTamperedEventIsRejected(t *testing.T) {
	founder, g := genesis(t)
	other, _ := identity.Generate()
	add, _ := store.NewAddEvent(founder, g.ClusterID, 1, other.ID.Raw(), other.Public)

	tampered := add
	tampered.Seq = 7
	if _, err := Verify([]store.ClusterEvent{g, tampered}); err == nil {
		t.Fatal("tampered event verified")
	}
}

func TestEventFromNonMemberIsRejected(t *testing.T) {
	_, g := genesis(t)
	outsider, _ := identity.Generate()
	victim, _ := identity.Generate()

	add, err := store.NewAddEvent(outsider, g.ClusterID, 1, victim.ID.Raw(), victim.Public)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify([]store.ClusterEvent{g, add}); !errors.Is(err, ErrInvalidLog) {
		t.Fatalf("got %v, want ErrInvalidLog", err)
	}
}

func TestLogMustStartWithGenesis(t *testing.T) {
	founder, g := genesis(t)
	other, _ := identity.Generate()
	add, _ := store.NewAddEvent(founder, g.ClusterID, 1, other.ID.Raw(), other.Public)

	if _, err := Verify([]store.ClusterEvent{add}); err == nil {
		t.Fatal("a log without genesis verified")
	}
	if _, err := Verify(nil); err == nil {
		t.Fatal("an empty log verified")
	}
}

func TestClusterIDMustDeriveFromFounder(t *testing.T) {
	founder, g := genesis(t)
	g.ClusterID = "WRONGCLUSTERID00"
	if _, err := Verify([]store.ClusterEvent{g}); err == nil {
		t.Fatal("a forged cluster id verified")
	}
	_ = founder
}

func TestReAddingABlockedNodeIsRejected(t *testing.T) {
	founder, g := genesis(t)
	other, _ := identity.Generate()

	add, _ := store.NewAddEvent(founder, g.ClusterID, 1, other.ID.Raw(), other.Public)

	block := g
	block.Seq = 2
	block.Type = store.EventBlock
	block.SubjectID = other.ID.Raw()
	block.SubjectKey = other.Public
	block.Sig = founder.Sign(store.EventPayload(block))

	readd, _ := store.NewAddEvent(founder, g.ClusterID, 3, other.ID.Raw(), other.Public)

	if _, err := Verify([]store.ClusterEvent{g, add, block, readd}); err == nil {
		t.Fatal("re-adding a blocked node verified")
	}
}

func TestRemoveDropsMembership(t *testing.T) {
	founder, g := genesis(t)
	other, _ := identity.Generate()

	add, _ := store.NewAddEvent(founder, g.ClusterID, 1, other.ID.Raw(), other.Public)

	remove := g
	remove.Seq = 2
	remove.Type = store.EventRemove
	remove.SubjectID = other.ID.Raw()
	remove.SubjectKey = other.Public
	remove.Sig = founder.Sign(store.EventPayload(remove))

	members, err := Verify([]store.ClusterEvent{g, add, remove})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if members.IsMember(other.ID.Raw()) {
		t.Fatal("removed node is still a member")
	}
}
