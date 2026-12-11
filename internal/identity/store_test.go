package identity

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTripPreservesIdentity(t *testing.T) {
	root := t.TempDir()
	want, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := want.Save(root); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ID != want.ID {
		t.Fatalf("ID = %s, want %s", got.ID, want.ID)
	}
	if !got.Public.Equal(want.Public) {
		t.Fatal("public key changed across save/load")
	}
}

func TestSaveUsesRestrictivePermissions(t *testing.T) {
	root := t.TempDir()
	id, _ := Generate()
	if err := id.Save(root); err != nil {
		t.Fatal(err)
	}

	keyInfo, err := os.Stat(KeyPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if mode := keyInfo.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", mode)
	}

	dirInfo, err := os.Stat(filepath.Dir(KeyPath(root)))
	if err != nil {
		t.Fatal(err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Fatalf("identity dir mode = %04o, want 0700", mode)
	}
}

func TestLoadRejectsGroupReadableKey(t *testing.T) {
	root := t.TempDir()
	id, _ := Generate()
	if err := id.Save(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(KeyPath(root), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("Load accepted a group-readable private key")
	}
}

func TestLoadRejectsTruncatedKey(t *testing.T) {
	root := t.TempDir()
	id, _ := Generate()
	if err := id.Save(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(KeyPath(root), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("Load accepted a truncated key")
	}
}

func TestLoadOrCreateGeneratesOnce(t *testing.T) {
	root := t.TempDir()

	first, created, err := LoadOrCreate(root)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if !created {
		t.Fatal("expected a fresh identity")
	}

	second, created, err := LoadOrCreate(root)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if created {
		t.Fatal("expected the existing identity to be reused")
	}
	if first.ID != second.ID {
		t.Fatalf("identity changed: %s -> %s", first.ID, second.ID)
	}
}
