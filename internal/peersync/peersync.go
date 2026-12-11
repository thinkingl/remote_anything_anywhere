// Package peersync keeps cluster membership converged between nodes that
// happen to be talking to each other.
//
// There is no broadcast in this design and no always-on connection: a node
// exchanges its log whenever it opens a connection, and merges whatever comes
// back. That is enough for eventual consistency and requires no infrastructure.
package peersync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// ErrDifferentCluster means the peer belongs to another cluster, which is not
// an error worth failing a connection over: friends are not cluster members.
var ErrDifferentCluster = errors.New("peersync: peer belongs to another cluster")

// Exchange runs a membership sync with the peer behind conn.
//
// It must complete before any resource request is sent on the same connection,
// or the peer may still consider this node a stranger when the request lands.
func Exchange(ctx context.Context, conn *transport.Conn, st *store.Store, clusterID string, self identity.NodeID) error {
	stream, err := conn.QUIC().OpenStreamSync(ctx)
	if err != nil {
		return fmt.Errorf("peersync: open stream: %w", err)
	}
	defer stream.Close()

	events, err := st.ListClusterEvents(clusterID)
	if err != nil {
		return err
	}
	req := &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_ClusterSync{ClusterSync: &raav1.ClusterSyncRequest{
			ClusterId: clusterID,
			Events:    toProto(events),
		}},
	}
	if err := wire.WriteFrame(stream, req); err != nil {
		return fmt.Errorf("peersync: send request: %w", err)
	}

	var resp raav1.ClusterSyncResponse
	if err := wire.ReadFrame(stream, &resp); err != nil {
		return fmt.Errorf("peersync: read response: %w", err)
	}
	if msg := resp.GetError(); msg != "" {
		if msg == "different cluster" {
			return ErrDifferentCluster
		}
		return fmt.Errorf("peersync: peer refused: %s", msg)
	}

	theirEvents := fromProto(resp.GetEvents())
	members, err := cluster.Verify(theirEvents)
	if err != nil {
		return fmt.Errorf("peersync: %w", err)
	}
	if len(theirEvents) > 0 && theirEvents[0].ClusterID != clusterID {
		return ErrDifferentCluster
	}
	if err := st.InsertClusterEvents(theirEvents); err != nil {
		return err
	}
	return RecordMembers(st, clusterID, members, self)
}

// RecordMembers makes the peer table reflect a verified member set.
//
// Existing rows are updated, never deleted: a member missing from a stale log
// is not evidence that the member was removed.
func RecordMembers(st *store.Store, clusterID string, members cluster.Members, self identity.NodeID) error {
	for id, key := range members {
		if id == self.Raw() {
			continue
		}
		peerID, err := identity.ParseNodeID(id)
		if err != nil {
			return fmt.Errorf("peersync: log contains an invalid node id %q", id)
		}
		if len(key) != ed25519.PublicKeySize {
			return fmt.Errorf("peersync: log contains a malformed key for %s", id)
		}
		existing, err := st.GetPeer(peerID)
		// The store wraps ErrNotFound, so this must use errors.Is; a direct
		// comparison silently turns "new member" into a storage error.
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		existing.NodeID = peerID
		existing.PublicKey = key
		existing.ClusterID = clusterID
		existing.Relation = store.RelationCluster
		if err := st.UpsertPeer(existing); err != nil {
			return err
		}
	}
	return nil
}

func toProto(events []store.ClusterEvent) []*raav1.ClusterEvent {
	out := make([]*raav1.ClusterEvent, 0, len(events))
	for _, e := range events {
		out = append(out, &raav1.ClusterEvent{
			ClusterId:  e.ClusterID,
			Seq:        e.Seq,
			Type:       string(e.Type),
			SubjectId:  e.SubjectID,
			SubjectKey: e.SubjectKey,
			ById:       e.ByID,
			ByKey:      e.ByKey,
			Sig:        e.Sig,
			Ts:         e.TS,
		})
	}
	return out
}

func fromProto(events []*raav1.ClusterEvent) []store.ClusterEvent {
	out := make([]store.ClusterEvent, 0, len(events))
	for _, e := range events {
		out = append(out, store.ClusterEvent{
			ClusterID:  e.GetClusterId(),
			Seq:        e.GetSeq(),
			Type:       store.EventType(e.GetType()),
			SubjectID:  e.GetSubjectId(),
			SubjectKey: ed25519.PublicKey(e.GetSubjectKey()),
			ByID:       e.GetById(),
			ByKey:      ed25519.PublicKey(e.GetByKey()),
			Sig:        e.GetSig(),
			TS:         e.GetTs(),
		})
	}
	return out
}
