package store

import (
	"fmt"
)

// AuditEntry is one fact about something this node did or that happened to it.
//
// Entries are append-only. The database enforces that with triggers, so a bug
// cannot quietly rewrite history.
type AuditEntry struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	Actor  string `json:"actor"`  // node id, or "local"
	Target string `json:"target"` // node id, resource id, ...
	Action string `json:"action"` // stable verb, e.g. "peer.trust"
	Result string `json:"result"` // "ok" | "denied" | "error"
	Detail string `json:"detail"` // JSON object; empty is normalised to "{}"
}

// AppendAudit writes an entry and returns it with the assigned id.
func (s *Store) AppendAudit(e AuditEntry) (AuditEntry, error) {
	if e.Action == "" {
		return AuditEntry{}, fmt.Errorf("store: audit entry has no action")
	}
	if e.TS == 0 {
		e.TS = Now()
	}
	if e.Result == "" {
		e.Result = "ok"
	}
	if e.Detail == "" {
		e.Detail = "{}"
	}
	res, err := s.db.Exec(`
		INSERT INTO audit (ts, actor, target, action, result, detail)
		VALUES (?, ?, ?, ?, ?, ?)`,
		e.TS, e.Actor, e.Target, e.Action, e.Result, e.Detail)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("store: append audit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return AuditEntry{}, fmt.Errorf("store: audit id: %w", err)
	}
	e.ID = id
	return e, nil
}

// ListAudit returns up to limit entries, newest first. limit <= 0 means 100.
func (s *Store) ListAudit(limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(`
		SELECT id, ts, actor, target, action, result, detail
		FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	defer rows.Close()

	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.Actor, &e.Target, &e.Action, &e.Result, &e.Detail); err != nil {
			return nil, fmt.Errorf("store: scan audit: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
