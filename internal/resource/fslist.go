package resource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"time"
)

// maxListEntries bounds a single listing so that one request cannot exhaust
// memory.
const maxListEntries = 10000

// FSList exposes the entries of one directory tree.
//
// It lists names, sizes and modes. It does not expose absolute paths: a peer
// should learn what exists under the share, not where the share lives.
type FSList struct {
	ID         string
	Title      string
	Visibility Visibility
	root       string // absolute, symlink-resolved
}

// NewFSList validates root and returns a resource for it.
func NewFSList(id, title, root string, vis Visibility) (*FSList, error) {
	resolved, err := resolveShareRoot(root)
	if err != nil {
		return nil, err
	}
	if vis == "" {
		vis = VisibleGranted
	}
	return &FSList{ID: id, Title: title, Visibility: vis, root: resolved}, nil
}

// Kind implements Resource.
func (r *FSList) Kind() string { return "fs.list" }

// Describe implements Resource.
func (r *FSList) Describe() Manifest {
	return Manifest{
		ID:         r.ID,
		Kind:       r.Kind(),
		Title:      r.Title,
		Visibility: r.Visibility,
		Operations: []string{"list"},
	}
}

type listArgs struct {
	Path string `json:"path"`
}

// Entry is one directory entry as seen by a peer.
type Entry struct {
	Name     string `json:"name"`
	Dir      bool   `json:"dir"`
	Size     int64  `json:"size"`
	Mode     string `json:"mode"`
	Modified string `json:"modified"`
}

// Serve implements Resource.
func (r *FSList) Serve(ctx context.Context, sess *Session) error {
	if sess.Operation != "list" {
		return fmt.Errorf("resource: %s does not support %q", r.Kind(), sess.Operation)
	}
	var args listArgs
	if len(sess.Args) > 0 {
		if err := json.Unmarshal(sess.Args, &args); err != nil {
			return fmt.Errorf("resource: malformed arguments: %w", err)
		}
	}

	full, err := safeResolve(r.root, args.Path)
	if err != nil {
		return err
	}

	entries, err := os.ReadDir(full)
	if err != nil {
		// Do not echo the resolved path: it would leak the local layout.
		return fmt.Errorf("resource: cannot read directory: %w", errUnreadable(err))
	}

	out := make([]Entry, 0, len(entries))
	for i, e := range entries {
		if i >= maxListEntries {
			break
		}
		info, err := e.Info()
		if err != nil {
			continue // raced with a delete; skip rather than fail the listing
		}
		out = append(out, Entry{
			Name:     e.Name(),
			Dir:      e.IsDir(),
			Size:     info.Size(),
			Mode:     info.Mode().String(),
			Modified: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return out[i].Name < out[j].Name
	})

	enc := json.NewEncoder(sess.Out)
	return enc.Encode(out)
}

// errUnreadable flattens filesystem errors so a peer cannot distinguish
// "permission denied" from "does not exist" and probe the machine.
func errUnreadable(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return errors.New("permission denied")
	}
	return errors.New("not readable")
}
