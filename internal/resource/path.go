package resource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPathOutsideRoot is returned when a request tries to escape the shared
// directory, by traversal or by symlink.
var ErrPathOutsideRoot = errors.New("resource: path is outside the shared root")

// safeResolve maps a peer-supplied relative path to a real path under root.
//
// Three checks, because each alone is insufficient: reject absolute paths,
// reject traversal after cleaning, and re-check after resolving symlinks. The
// last one is what stops a link inside the share from pointing outside it.
func safeResolve(root, rel string) (string, error) {
	if rel == "" {
		rel = "."
	}
	if filepath.IsAbs(rel) {
		return "", ErrPathOutsideRoot
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", ErrPathOutsideRoot
	}

	full := filepath.Join(root, clean)
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errNoSuchPath
		}
		return "", errNotReadable
	}
	back, err := filepath.Rel(root, resolved)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", ErrPathOutsideRoot
	}
	return resolved, nil
}

// resolveShareRoot validates a directory that will be exposed to peers.
func resolveShareRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resource: resolve root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resource: resolve root symlinks: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("resource: stat root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("resource: root %s is not a directory", resolved)
	}
	return resolved, nil
}

var (
	// errNoSuchPath and errNotReadable are deliberately coarse: distinguishing
	// them precisely turns the resource into a probe.
	errNoSuchPath  = errors.New("resource: no such file or directory")
	errNotReadable = errors.New("resource: not readable")
)
