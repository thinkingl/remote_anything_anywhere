package resource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// maxReadSize bounds one read. The limit exists so a peer cannot ask for a
// terabyte by accident and hold the node's disk busy; it is checked with Stat
// before opening, not by counting bytes after the fact.
const maxReadSize = 1 << 30 // 1 GiB

// FSRead exposes the contents of files under one directory tree.
type FSRead struct {
	ID         string
	Title      string
	Visibility Visibility
	root       string
}

// NewFSRead validates root and returns a resource for it.
func NewFSRead(id, title, root string, vis Visibility) (*FSRead, error) {
	resolved, err := resolveShareRoot(root)
	if err != nil {
		return nil, err
	}
	if vis == "" {
		vis = VisibleGranted
	}
	return &FSRead{ID: id, Title: title, Visibility: vis, root: resolved}, nil
}

// Kind implements Resource.
func (r *FSRead) Kind() string { return "fs.read" }

// Describe implements Resource.
func (r *FSRead) Describe() Manifest {
	return Manifest{
		ID:         r.ID,
		Kind:       r.Kind(),
		Title:      r.Title,
		Visibility: r.Visibility,
		Operations: []string{"read"},
	}
}

type readArgs struct {
	Path string `json:"path"`
}

// Serve implements Resource.
func (r *FSRead) Serve(ctx context.Context, sess *Session) error {
	if sess.Operation != "read" {
		return fmt.Errorf("resource: %s does not support %q", r.Kind(), sess.Operation)
	}
	var args readArgs
	if err := json.Unmarshal(sess.Args, &args); err != nil {
		return fmt.Errorf("resource: malformed arguments")
	}

	full, err := safeResolve(r.root, args.Path)
	if err != nil {
		return err
	}
	info, err := os.Stat(full)
	if err != nil {
		return errNoSuchPath
	}
	if info.IsDir() {
		return fmt.Errorf("resource: is a directory")
	}
	if info.Size() > maxReadSize {
		return fmt.Errorf("resource: file is too large to read")
	}

	f, err := os.Open(full)
	if err != nil {
		return errNotReadable
	}
	defer f.Close()

	if _, err := io.Copy(sess.Out, f); err != nil {
		return fmt.Errorf("resource: read failed")
	}
	return nil
}
