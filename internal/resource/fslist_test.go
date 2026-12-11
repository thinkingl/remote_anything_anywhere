package resource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newTestFS(t *testing.T) (*FSList, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := NewFSList("files", "Test share", root, VisibleGranted)
	if err != nil {
		t.Fatalf("NewFSList: %v", err)
	}
	return res, root
}

func serve(t *testing.T, res *FSList, args string) ([]Entry, error) {
	t.Helper()
	var buf bytes.Buffer
	sess := &Session{Operation: "list", Args: []byte(args), Out: &buf}
	err := res.Serve(context.Background(), sess)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	if err := json.Unmarshal(buf.Bytes(), &entries); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	return entries, nil
}

func TestFSListListsRootSortedDirectoriesFirst(t *testing.T) {
	res, _ := newTestFS(t)

	entries, err := serve(t, res, `{"path":"."}`)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
	if entries[0].Name != "sub" || !entries[0].Dir {
		t.Fatalf("first entry = %+v, want the directory", entries[0])
	}
	if entries[1].Name != "a.txt" || entries[1].Dir {
		t.Fatalf("second entry = %+v", entries[1])
	}
	if entries[1].Size != 5 {
		t.Fatalf("size = %d, want 5", entries[1].Size)
	}
}

func TestFSListListsSubdirectory(t *testing.T) {
	res, _ := newTestFS(t)
	entries, err := serve(t, res, `{"path":"sub"}`)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "b.txt" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestFSListRejectsTraversal(t *testing.T) {
	res, _ := newTestFS(t)
	for _, path := range []string{"..", "../", "../../etc", "sub/../..", "/etc", "/"} {
		if _, err := serve(t, res, `{"path":"`+path+`"}`); !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("path %q: got %v, want ErrPathOutsideRoot", path, err)
		}
	}
}

func TestFSListRejectsSymlinkEscape(t *testing.T) {
	res, root := newTestFS(t)

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("classified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := serve(t, res, `{"path":"escape"}`); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("symlink escape: got %v, want ErrPathOutsideRoot", err)
	}
}

func TestFSListRejectsUnknownOperation(t *testing.T) {
	res, _ := newTestFS(t)
	var buf bytes.Buffer
	err := res.Serve(context.Background(), &Session{Operation: "write", Out: &buf})
	if err == nil {
		t.Fatal("unsupported operation was accepted")
	}
}

func TestFSListReportsMissingDirectoryCoarsely(t *testing.T) {
	res, _ := newTestFS(t)
	_, err := serve(t, res, `{"path":"nope"}`)
	if err == nil {
		t.Fatal("missing directory was listed")
	}
	if errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("missing directory reported as traversal: %v", err)
	}
}

func TestRegistryRejectsDuplicateIDs(t *testing.T) {
	reg := NewRegistry()
	res, _ := newTestFS(t)
	if err := reg.Register(res); err != nil {
		t.Fatal(err)
	}
	dup, err := NewFSList("files", "duplicate", t.TempDir(), VisibleGranted)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(dup); err == nil {
		t.Fatal("duplicate resource id was accepted")
	}
}
