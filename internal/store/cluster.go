package store

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/binary"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// EventType enumerates cluster membership events.
type EventType string

const (
	EventGenesis EventType = "genesis"
	EventAdd     EventType = "add"
	EventRemove  EventType = "remove"
	EventBlock   EventType = "block"
	EventUnblock EventType = "unblock"
)

// ClusterEvent is one signed statement about cluster membership.
//
// Membership is a log, not a shared secret: removing a node only requires
// appending an event, never rotating a key and redistributing it.
type ClusterEvent struct {
	ClusterID  string
	Seq        int64
	Type       EventType
	SubjectID  string
	SubjectKey ed25519.PublicKey
	ByID       string
	ByKey      ed25519.PublicKey
	Sig        []byte
	TS         int64
}

// EventPayload returns the canonical bytes that Sig covers.
//
// Every field is length-prefixed so that concatenation of adjacent fields can
// never be reinterpreted as a different event.
func EventPayload(e ClusterEvent) []byte {
	var buf bytes.Buffer
	buf.WriteString("raa/v1/cluster-event")
	writeField(&buf, []byte(e.ClusterID))
	var seq [8]byte
	binary.BigEndian.PutUint64(seq[:], uint64(e.Seq))
	buf.Write(seq[:])
	writeField(&buf, []byte(e.Type))
	writeField(&buf, []byte(e.SubjectID))
	writeField(&buf, e.SubjectKey)
	writeField(&buf, []byte(e.ByID))
	writeField(&buf, e.ByKey)
	return buf.Bytes()
}

func writeField(buf *bytes.Buffer, b []byte) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	buf.Write(n[:])
	buf.Write(b)
}

// NewGenesis builds and signs the first event of a cluster founded by id.
func NewGenesis(id *identity.Identity) (ClusterEvent, error) {
	e := ClusterEvent{
		ClusterID:  identity.DeriveClusterID(id.Public),
		Seq:        0,
		Type:       EventGenesis,
		SubjectID:  id.ID.Raw(),
		SubjectKey: id.Public,
		ByID:       id.ID.Raw(),
		ByKey:      id.Public,
		TS:         Now(),
	}
	e.Sig = id.Sign(EventPayload(e))
	return e, nil
}

// NewAddEvent builds and signs an event adding subject to clusterID.
func NewAddEvent(by *identity.Identity, clusterID string, seq int64, subjectID string, subjectKey ed25519.PublicKey) (ClusterEvent, error) {
	if clusterID == "" {
		return ClusterEvent{}, fmt.Errorf("store: add event needs a cluster id")
	}
	if got := identity.DeriveNodeID(subjectKey); got != identity.NodeID(subjectID) {
		return ClusterEvent{}, fmt.Errorf("store: subject id does not match its key")
	}
	e := ClusterEvent{
		ClusterID:  clusterID,
		Seq:        seq,
		Type:       EventAdd,
		SubjectID:  subjectID,
		SubjectKey: subjectKey,
		ByID:       by.ID.Raw(),
		ByKey:      by.Public,
		TS:         Now(),
	}
	e.Sig = by.Sign(EventPayload(e))
	return e, nil
}

// VerifyClusterEvent checks that the signature matches the signing key and that
// the subject and signer identifiers derive from the keys they claim.
func VerifyClusterEvent(e ClusterEvent) error {
	if len(e.ByKey) != ed25519.PublicKeySize || len(e.SubjectKey) != ed25519.PublicKeySize {
		return fmt.Errorf("store: cluster event has a malformed key")
	}
	if got, want := identity.DeriveNodeID(e.ByKey), identity.NodeID(e.ByID); got != want {
		return fmt.Errorf("store: signer id %s does not match its key", e.ByID)
	}
	if got, want := identity.DeriveNodeID(e.SubjectKey), identity.NodeID(e.SubjectID); got != want {
		return fmt.Errorf("store: subject id %s does not match its key", e.SubjectID)
	}
	if !identity.Verify(e.ByKey, EventPayload(e), e.Sig) {
		return fmt.Errorf("store: cluster event signature is invalid")
	}
	return nil
}

// AppendClusterEvent stores a verified event.
func (s *Store) AppendClusterEvent(e ClusterEvent) error {
	if e.TS == 0 {
		e.TS = Now()
	}
	_, err := s.db.Exec(`
		INSERT INTO cluster_events
			(cluster_id, seq, type, subject_id, subject_key, by_id, by_key, sig, ts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ClusterID, e.Seq, string(e.Type), e.SubjectID, []byte(e.SubjectKey),
		e.ByID, []byte(e.ByKey), e.Sig, e.TS)
	if err != nil {
		return fmt.Errorf("store: append cluster event: %w", err)
	}
	return nil
}

// ListClusterEvents returns a cluster's events in sequence order.
func (s *Store) ListClusterEvents(clusterID string) ([]ClusterEvent, error) {
	rows, err := s.db.Query(`
		SELECT cluster_id, seq, type, subject_id, subject_key, by_id, by_key, sig, ts
		FROM cluster_events WHERE cluster_id = ? ORDER BY seq`, clusterID)
	if err != nil {
		return nil, fmt.Errorf("store: list cluster events: %w", err)
	}
	defer rows.Close()

	var out []ClusterEvent
	for rows.Next() {
		var (
			e       ClusterEvent
			typ     string
			subjKey []byte
			byKey   []byte
		)
		if err := rows.Scan(&e.ClusterID, &e.Seq, &typ, &e.SubjectID, &subjKey, &e.ByID, &byKey, &e.Sig, &e.TS); err != nil {
			return nil, fmt.Errorf("store: scan cluster event: %w", err)
		}
		e.Type = EventType(typ)
		e.SubjectKey = ed25519.PublicKey(subjKey)
		e.ByKey = ed25519.PublicKey(byKey)
		out = append(out, e)
	}
	return out, rows.Err()
}

// NextSeq returns the next unused sequence number for a cluster.
func (s *Store) NextSeq(clusterID string) (int64, error) {
	var max sql.NullInt64
	row := s.db.QueryRow(`SELECT MAX(seq) FROM cluster_events WHERE cluster_id = ?`, clusterID)
	if err := row.Scan(&max); err != nil {
		return 0, fmt.Errorf("store: next seq: %w", err)
	}
	if !max.Valid {
		return 0, nil
	}
	return max.Int64 + 1, nil
}
