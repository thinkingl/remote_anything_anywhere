package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Grant allows one peer to use one resource of this node.
type Grant struct {
	PeerID     identity.NodeID
	ResourceID string
	// ExpiresAt is UTC microseconds; 0 means the grant does not expire.
	ExpiresAt int64
	CreatedBy string
	CreatedAt int64
}

// Expired reports whether the grant has lapsed at now (microseconds).
func (g Grant) Expired(now int64) bool {
	return g.ExpiresAt != 0 && now >= g.ExpiresAt
}

// UpsertGrant records or replaces a grant.
func (s *Store) UpsertGrant(g Grant) error {
	if g.PeerID == "" || g.ResourceID == "" {
		return errors.New("store: grant needs a peer and a resource")
	}
	if g.CreatedAt == 0 {
		g.CreatedAt = Now()
	}
	_, err := s.db.Exec(`
		INSERT INTO grants (peer_id, resource_id, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (peer_id, resource_id) DO UPDATE SET
			expires_at = excluded.expires_at,
			created_by = excluded.created_by`,
		g.PeerID.Raw(), g.ResourceID, g.ExpiresAt, g.CreatedBy, g.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: upsert grant: %w", err)
	}
	return nil
}

// GetGrant looks up one grant.
func (s *Store) GetGrant(peer identity.NodeID, resourceID string) (Grant, bool, error) {
	var (
		g      Grant
		peerID string
	)
	row := s.db.QueryRow(`
		SELECT peer_id, resource_id, expires_at, created_by, created_at
		FROM grants WHERE peer_id = ? AND resource_id = ?`, peer.Raw(), resourceID)
	err := row.Scan(&peerID, &g.ResourceID, &g.ExpiresAt, &g.CreatedBy, &g.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, nil
	}
	if err != nil {
		return Grant{}, false, fmt.Errorf("store: get grant: %w", err)
	}
	g.PeerID = peer
	return g, true, nil
}

// ListGrants returns every grant, newest first.
func (s *Store) ListGrants() ([]Grant, error) {
	rows, err := s.db.Query(`
		SELECT peer_id, resource_id, expires_at, created_by, created_at
		FROM grants ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list grants: %w", err)
	}
	defer rows.Close()

	var out []Grant
	for rows.Next() {
		var (
			g      Grant
			peerID string
		)
		if err := rows.Scan(&peerID, &g.ResourceID, &g.ExpiresAt, &g.CreatedBy, &g.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan grant: %w", err)
		}
		id, err := identity.ParseNodeID(peerID)
		if err != nil {
			return nil, fmt.Errorf("store: stored grant peer id %q is invalid", peerID)
		}
		g.PeerID = id
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteGrant revokes one grant.
func (s *Store) DeleteGrant(peer identity.NodeID, resourceID string) error {
	if _, err := s.db.Exec(`DELETE FROM grants WHERE peer_id = ? AND resource_id = ?`, peer.Raw(), resourceID); err != nil {
		return fmt.Errorf("store: delete grant: %w", err)
	}
	return nil
}
