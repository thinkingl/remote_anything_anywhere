package store

import (
	"fmt"
)

// ResourceRecord is a resource as persisted locally.
//
// The registry is configured at startup (a directory to share, a port to
// expose), but grants reference resources by id and need a row to point at.
// Syncing keeps the table an accurate mirror of what is actually running.
type ResourceRecord struct {
	ID         string
	Kind       string
	Params     string
	Visibility string
	Enabled    bool
}

// SyncResources makes the stored resource table match the given set.
//
// Rows not present are removed, which cascades to grants: a resource that is
// no longer served must not keep permissions alive.
func (s *Store) SyncResources(records []ResourceRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin resource sync: %w", err)
	}
	defer tx.Rollback()

	keep := make(map[string]bool, len(records))
	for _, r := range records {
		if r.Params == "" {
			r.Params = "{}"
		}
		if r.Visibility == "" {
			r.Visibility = "granted"
		}
		keep[r.ID] = true
		if _, err := tx.Exec(`
			INSERT INTO resources (id, kind, params, visibility, enabled, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET
				kind = excluded.kind,
				params = excluded.params,
				visibility = excluded.visibility,
				enabled = excluded.enabled`,
			r.ID, r.Kind, r.Params, r.Visibility, boolInt(r.Enabled), Now()); err != nil {
			return fmt.Errorf("store: upsert resource %s: %w", r.ID, err)
		}
	}

	rows, err := tx.Query(`SELECT id FROM resources`)
	if err != nil {
		return fmt.Errorf("store: list resources: %w", err)
	}
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan resource: %w", err)
		}
		if !keep[id] {
			stale = append(stale, id)
		}
	}
	rows.Close()

	for _, id := range stale {
		if _, err := tx.Exec(`DELETE FROM resources WHERE id = ?`, id); err != nil {
			return fmt.Errorf("store: delete resource %s: %w", id, err)
		}
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
