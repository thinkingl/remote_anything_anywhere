package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// StateClusterID is the node_state key holding the cluster this node belongs
// to. It is stored rather than derived because a node may join another node's
// cluster, after which its own key no longer names the cluster.
const StateClusterID = "cluster_id"

// GetState reads a node-wide value.
// Display names are set by the operator; they are metadata, not identity.
const (
	StateNodeName      = "node_name"
	StateClusterName   = "cluster_name"
	StateClusterNameAt = "cluster_name_at"
)

// StateConsoleURLs maps node id → the URL of that node's console, as
// configured by whoever runs the tunnels.
const StateConsoleURLs = "console_urls"

// StatePublicEntry stores the operator-declared public entry as JSON.
const StatePublicEntry = "public_entry"

func (s *Store) GetState(key string) (string, bool, error) {
	var value string
	err := s.db.QueryRow(`SELECT value FROM node_state WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: get state %q: %w", key, err)
	}
	return value, true, nil
}

// SetState writes a node-wide value.
func (s *Store) SetState(key, value string) error {
	_, err := s.db.Exec(`
		INSERT INTO node_state (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("store: set state %q: %w", key, err)
	}
	return nil
}

// InsertClusterEvents stores events that may already be present, which is the
// normal case when syncing a log that overlaps our own.
func (s *Store) InsertClusterEvents(events []ClusterEvent) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin cluster sync: %w", err)
	}
	defer tx.Rollback()

	for _, e := range events {
		if _, err := tx.Exec(`
			INSERT INTO cluster_events
				(cluster_id, seq, type, subject_id, subject_key, by_id, by_key, sig, ts)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (cluster_id, seq) DO NOTHING`,
			e.ClusterID, e.Seq, string(e.Type), e.SubjectID, []byte(e.SubjectKey),
			e.ByID, []byte(e.ByKey), e.Sig, e.TS); err != nil {
			return fmt.Errorf("store: insert cluster event %d: %w", e.Seq, err)
		}
	}
	return tx.Commit()
}
