package node

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/lockfile"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

func layoutFor(t *testing.T) paths.Layout {
	t.Helper()
	root := t.TempDir()
	return paths.Layout{
		Instance: paths.DefaultInstance,
		DataRoot: root,
		LockFile: filepath.Join(root, "instance.lock"),
		DBFile:   filepath.Join(root, "raa.db"),
	}
}

func TestOpenCreatesIdentityAndGenesis(t *testing.T) {
	layout := layoutFor(t)
	n, err := Open(layout, Options{CreateIdentity: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer n.Close()

	if n.ID == nil || n.ID.ID == "" {
		t.Fatal("no identity")
	}
	if n.ClusterID == "" {
		t.Fatal("no cluster id")
	}

	events, err := n.Store.ListClusterEvents(n.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != store.EventGenesis {
		t.Fatalf("cluster events = %+v, want exactly one genesis", events)
	}
	if err := store.VerifyClusterEvent(events[0]); err != nil {
		t.Fatalf("genesis does not verify: %v", err)
	}

	entries, err := n.Store.ListAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "cluster.genesis" {
		t.Fatalf("audit = %+v", entries)
	}

	if _, err := os.Stat(layout.DBFile); err != nil {
		t.Fatalf("database file missing: %v", err)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	layout := layoutFor(t)

	first, err := Open(layout, Options{CreateIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	id := first.ID.ID
	first.Close()

	second, err := Open(layout, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	if second.ID.ID != id {
		t.Fatalf("identity changed: %s -> %s", id, second.ID.ID)
	}
	events, err := second.Store.ListClusterEvents(second.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("genesis was duplicated: %d events", len(events))
	}
}

func TestOpenRefusesASecondLiveInstance(t *testing.T) {
	layout := layoutFor(t)

	first, err := Open(layout, Options{CreateIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	if _, err := Open(layout, Options{}); !errors.Is(err, lockfile.ErrHeld) {
		t.Fatalf("second Open: got %v, want ErrHeld", err)
	}
}

func TestOpenWithoutIdentityDoesNotCreateOne(t *testing.T) {
	layout := layoutFor(t)
	if _, err := Open(layout, Options{}); err == nil {
		t.Fatal("opened a node with no identity")
	}
	// The failed attempt must not leave an identity behind, or the next
	// `raa init` would silently adopt it.
	if _, err := os.Stat(filepath.Join(layout.DataRoot, "identity", "node.key")); err == nil {
		t.Fatal("a failed open created an identity file")
	}
}

func TestAuditRecords(t *testing.T) {
	layout := layoutFor(t)
	n, err := Open(layout, Options{CreateIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()

	if err := n.Audit("local", "peer-x", "peer.connect", "ok", `{"addr":"127.0.0.1:1"}`); err != nil {
		t.Fatalf("Audit: %v", err)
	}
	entries, err := n.Store.ListAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d audit entries, want 2", len(entries))
	}
	if entries[0].Action != "peer.connect" {
		t.Fatalf("newest entry = %q", entries[0].Action)
	}
}
