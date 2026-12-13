// Package store is the node's local persistence: peers, cluster events,
// grants, and an append-only audit log.
//
// Everything here is local to one node. There is no shared database and no
// server to talk to, which is why SQLite is enough and why the audit triggers
// can be enforced by the engine rather than by discipline.
package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Store owns the database handle.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path +
		"?_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// A single writer keeps SQLITE_BUSY out of the picture; reads are fast
	// enough that serialising them costs nothing at this scale.
	db.SetMaxOpenConns(1)

	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// The data root is already 0700, but the database holds peer keys and
	// cluster events: do not rely on the directory alone.
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: restrict permissions on %s: %w", path, err)
	}
	return s, nil
}

// Close releases the handle.
func (s *Store) Close() error { return s.db.Close() }

// Path reports the database file.
func (s *Store) Path() string { return s.path }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("store: create schema_version: %w", err)
	}
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			checksum   TEXT    NOT NULL,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	var current int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&current); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	// A database written by a newer binary may contain columns and tables this
	// one does not understand. Refusing to start is the only safe answer;
	// guessing tends to corrupt what it was meant to protect.
	if current > len(migrations) {
		return fmt.Errorf("store: database schema is version %d, this binary knows %d: downgrade is not supported", current, len(migrations))
	}
	if err := s.verifyMigrationChecksums(current); err != nil {
		return err
	}

	for i := current; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("store: begin migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, i+1); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: record migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO schema_migrations (version, checksum, applied_at) VALUES (?, ?, ?)`,
			i+1, migrationChecksum(migrations[i]), Now(),
		); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: record migration checksum %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %d: %w", i+1, err)
		}
	}
	return nil
}

// verifyMigrationChecksums detects an edited historical migration.
//
// Only versions recorded with a checksum are checked: databases created before
// checksums existed have none, and inventing one for them would compare the
// stored value against the very text it was supposed to guard.
func (s *Store) verifyMigrationChecksums(current int) error {
	rows, err := s.db.Query(`SELECT version, checksum FROM schema_migrations WHERE version <= ?`, current)
	if err != nil {
		return fmt.Errorf("store: read migration checksums: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		var want string
		if err := rows.Scan(&version, &want); err != nil {
			return err
		}
		if want == "" || version < 1 || version > len(migrations) {
			continue
		}
		if got := migrationChecksum(migrations[version-1]); got != want {
			return fmt.Errorf("store: migration %d was modified after it ran (checksum %s, recorded %s)", version, shortSum(got), shortSum(want))
		}
	}
	return rows.Err()
}

// shortSum trims a digest for a message without assuming its length.
func shortSum(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func migrationChecksum(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

// Now returns the current time in the store's canonical unit: UTC
// microseconds since the epoch.
func Now() int64 { return time.Now().UTC().UnixMicro() }

// ErrNotFound is returned when a lookup misses.
var ErrNotFound = errors.New("store: not found")
