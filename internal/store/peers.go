package store

import (
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Relation is how another node relates to this one.
type Relation string

const (
	// RelationFriend is a cross-cluster friendship: per-resource grants only.
	RelationFriend Relation = "friend"
	// RelationCluster is membership of the same user's cluster: full sharing,
	// including administrative authority.
	RelationCluster Relation = "cluster"
)

// Peer is a node we have verified and chosen to remember.
type Peer struct {
	NodeID    identity.NodeID
	PublicKey ed25519.PublicKey
	ClusterID string
	Alias     string
	Relation  Relation
	LastAddr  string
	CreatedAt int64
	UpdatedAt int64
}

// UpsertPeer inserts or updates a peer. The creation time of an existing row is
// preserved: a peer's age is a fact about the relationship, not a cache.
func (s *Store) UpsertPeer(p Peer) error {
	if p.NodeID == "" {
		return errors.New("store: peer has no node id")
	}
	if len(p.PublicKey) != ed25519.PublicKeySize {
		return errors.New("store: peer has a malformed public key")
	}
	if p.Relation != RelationFriend && p.Relation != RelationCluster {
		return fmt.Errorf("store: unknown relation %q", p.Relation)
	}
	now := Now()
	if p.CreatedAt == 0 {
		p.CreatedAt = now
	}
	if p.UpdatedAt == 0 {
		p.UpdatedAt = now
	}

	_, err := s.db.Exec(`
		INSERT INTO peers (node_id, public_key, cluster_id, alias, relation, last_addr, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET
			public_key = excluded.public_key,
			cluster_id = excluded.cluster_id,
			alias      = excluded.alias,
			relation   = excluded.relation,
			last_addr  = excluded.last_addr,
			updated_at = excluded.updated_at`,
		p.NodeID.Raw(), []byte(p.PublicKey), p.ClusterID, p.Alias, string(p.Relation), p.LastAddr, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: upsert peer %s: %w", p.NodeID, err)
	}
	return nil
}

// GetPeer returns one peer, or ErrNotFound.
func (s *Store) GetPeer(id identity.NodeID) (Peer, error) {
	row := s.db.QueryRow(`
		SELECT node_id, public_key, cluster_id, alias, relation, last_addr, created_at, updated_at
		FROM peers WHERE node_id = ?`, id.Raw())
	p, err := scanPeer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, fmt.Errorf("%w: peer %s", ErrNotFound, id)
	}
	if err != nil {
		return Peer{}, fmt.Errorf("store: get peer %s: %w", id, err)
	}
	return p, nil
}

// ListPeers returns all peers ordered by node id, which keeps output stable.
func (s *Store) ListPeers() ([]Peer, error) {
	rows, err := s.db.Query(`
		SELECT node_id, public_key, cluster_id, alias, relation, last_addr, created_at, updated_at
		FROM peers ORDER BY node_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list peers: %w", err)
	}
	defer rows.Close()

	var out []Peer
	for rows.Next() {
		p, err := scanPeer(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan peer: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePeer forgets a peer.
func (s *Store) DeletePeer(id identity.NodeID) error {
	if _, err := s.db.Exec(`DELETE FROM peers WHERE node_id = ?`, id.Raw()); err != nil {
		return fmt.Errorf("store: delete peer %s: %w", id, err)
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanPeer(sc scanner) (Peer, error) {
	var (
		p        Peer
		nodeID   string
		pub      []byte
		relation string
	)
	if err := sc.Scan(&nodeID, &pub, &p.ClusterID, &p.Alias, &relation, &p.LastAddr, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return Peer{}, err
	}
	id, err := identity.ParseNodeID(nodeID)
	if err != nil {
		return Peer{}, fmt.Errorf("stored peer id %q is invalid: %w", nodeID, err)
	}
	p.NodeID = id
	p.PublicKey = ed25519.PublicKey(pub)
	p.Relation = Relation(relation)
	return p, nil
}
