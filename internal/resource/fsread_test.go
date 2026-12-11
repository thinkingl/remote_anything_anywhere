package resource

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestRead(t *testing.T) (*FSRead, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "nested.txt"), []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := NewFSRead("files.read", "Test read", root, VisibleGranted)
	if err != nil {
		t.Fatalf("NewFSRead: %v", err)
	}
	return res, root
}

func read(t *testing.T, res *FSRead, args string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := res.Serve(context.Background(), &Session{Operation: "read", Args: []byte(args), Out: &buf})
	return buf.String(), err
}

func TestFSReadReturnsFileContents(t *testing.T) {
	res, _ := newTestRead(t)

	got, err := read(t, res, `{"path":"hello.txt"}`)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if got != "hello world" {
		t.Fatalf("content = %q", got)
	}
}

func TestFSReadReadsNestedFile(t *testing.T) {
	res, _ := newTestRead(t)
	got, err := read(t, res, `{"path":"sub/nested.txt"}`)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if got != "nested" {
		t.Fatalf("content = %q", got)
	}
}

func TestFSReadRejectsTraversal(t *testing.T) {
	res, _ := newTestRead(t)
	for _, path := range []string{"..", "../etc/passwd", "/etc/passwd", "sub/../../etc/passwd"} {
		if _, err := read(t, res, `{"path":"`+path+`"}`); !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("path %q: got %v, want ErrPathOutsideRoot", path, err)
		}
	}
}

func TestFSReadRejectsSymlinkEscape(t *testing.T) {
	res, root := newTestRead(t)

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("classified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := read(t, res, `{"path":"escape/secret.txt"}`); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("symlink escape: got %v, want ErrPathOutsideRoot", err)
	}
}

func TestFSReadRejectsDirectory(t *testing.T) {
	res, _ := newTestRead(t)
	if _, err := read(t, res, `{"path":"sub"}`); err == nil {
		t.Fatal("reading a directory succeeded")
	}
}

func TestFSReadReportsMissingFileCoarsely(t *testing.T) {
	res, _ := newTestRead(t)
	_, err := read(t, res, `{"path":"nope.txt"}`)
	if err == nil {
		t.Fatal("missing file was read")
	}
	if !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("error = %v", err)
	}
}

func TestFSReadRejectsUnknownOperation(t *testing.T) {
	res, _ := newTestRead(t)
	var buf bytes.Buffer
	if err := res.Serve(context.Background(), &Session{Operation: "write", Out: &buf}); err == nil {
		t.Fatal("unsupported operation was accepted")
	}
}
