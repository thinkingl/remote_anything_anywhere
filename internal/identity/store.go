package identity

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// KeyDir is the directory, relative to a node's data root, holding keys.
	KeyDir = "identity"
	// KeyFile is the private key file inside KeyDir.
	KeyFile = "node.key"
	// keySize is the raw ed25519 private key (seed || public half).
	keySize = ed25519.PrivateKeySize
)

// KeyPath returns <dataRoot>/identity/node.key.
func KeyPath(dataRoot string) string {
	return filepath.Join(dataRoot, KeyDir, KeyFile)
}

// Load reads and validates the identity stored under dataRoot.
//
// It refuses keys whose file mode is more permissive than 0600: a world- or
// group-readable private key has already leaked, and silently continuing
// would hide that.
func Load(dataRoot string) (*Identity, error) {
	path := KeyPath(dataRoot)
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("identity: stat %s: %w", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("identity: %s must not be accessible by group or others (mode %04o)", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("identity: read %s: %w", path, err)
	}
	if len(raw) != keySize {
		return nil, fmt.Errorf("identity: %s is %d bytes, want %d", path, len(raw), keySize)
	}
	return FromPrivate(ed25519.PrivateKey(raw))
}

// Exists reports whether an identity file is present under dataRoot.
func Exists(dataRoot string) bool {
	info, err := os.Stat(KeyPath(dataRoot))
	return err == nil && info.Mode().IsRegular()
}

// Save writes the identity under dataRoot with restrictive permissions.
//
// The write is atomic: a crash mid-write must never leave a truncated key,
// because a truncated key is indistinguishable from a lost identity.
func (i *Identity) Save(dataRoot string) error {
	dir := filepath.Join(dataRoot, KeyDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("identity: create %s: %w", dir, err)
	}
	// MkdirAll does not tighten an existing directory.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("identity: chmod %s: %w", dir, err)
	}

	path := KeyPath(dataRoot)
	tmp, err := os.CreateTemp(dir, ".node.key.*")
	if err != nil {
		return fmt.Errorf("identity: create temp key: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		// Best effort: remove the temp file if we did not rename it.
		_ = os.Remove(tmpName)
	}()

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: chmod temp key: %w", err)
	}
	if _, err := tmp.Write(i.Private); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: write temp key: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: sync temp key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("identity: close temp key: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("identity: rename key into place: %w", err)
	}
	return nil
}

// LoadOrCreate returns the stored identity, generating and saving one if the
// data root has none. The boolean reports whether a new identity was created.
func LoadOrCreate(dataRoot string) (*Identity, bool, error) {
	if Exists(dataRoot) {
		id, err := Load(dataRoot)
		return id, false, err
	}
	id, err := Generate()
	if err != nil {
		return nil, false, err
	}
	if err := id.Save(dataRoot); err != nil {
		return nil, false, err
	}
	return id, true, nil
}

// EnsureNotWorldReadable is a defensive check used on startup for every
// sensitive file we own. It returns nil when the file is missing.
func EnsureNotWorldReadable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("identity: %s is accessible by group or others (mode %04o)", path, info.Mode().Perm())
	}
	return nil
}
