// Package cluster validates a cluster's membership log.
//
// Membership is decided by the log and nothing else: a node is a member if, and
// only if, a signed chain of events says so. Any peer can check that claim
// without trusting the node making it.
package cluster

import (
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// ErrInvalidLog is returned for any log that does not verify.
var ErrInvalidLog = errors.New("cluster: membership log is invalid")

// Members is the verified member set of a cluster, keyed by node id.
type Members map[string]ed25519.PublicKey

// Verify checks a log and returns its members.
//
// The rules are deliberately narrow: the first event must be the genesis for
// the claimed cluster, every event must be signed by a member that was valid at
// that point in the log, and removal wins over concurrent addition.
func Verify(events []store.ClusterEvent) (Members, error) {
	if len(events) == 0 {
		return nil, fmt.Errorf("%w: empty log", ErrInvalidLog)
	}

	genesis := events[0]
	if genesis.Type != store.EventGenesis {
		return nil, fmt.Errorf("%w: first event is not genesis", ErrInvalidLog)
	}
	if got := identity.DeriveClusterID(genesis.SubjectKey); got != genesis.ClusterID {
		return nil, fmt.Errorf("%w: cluster id does not derive from the founding key", ErrInvalidLog)
	}
	if genesis.SubjectID != genesis.ByID {
		return nil, fmt.Errorf("%w: genesis is not self-signed", ErrInvalidLog)
	}

	members := Members{genesis.SubjectID: genesis.SubjectKey}
	blocked := map[string]bool{}

	for i, e := range events {
		if e.ClusterID != genesis.ClusterID {
			return nil, fmt.Errorf("%w: event %d belongs to another cluster", ErrInvalidLog, i)
		}
		if err := store.VerifyClusterEvent(e); err != nil {
			return nil, fmt.Errorf("%w: event %d: %v", ErrInvalidLog, i, err)
		}
		if i == 0 {
			continue
		}

		// The signer must have been a member when it signed.
		key, ok := members[e.ByID]
		if !ok || !key.Equal(e.ByKey) {
			return nil, fmt.Errorf("%w: event %d signed by a non-member", ErrInvalidLog, i)
		}

		switch e.Type {
		case store.EventAdd:
			if blocked[e.SubjectID] {
				// Re-adding a blocked node needs the block lifted explicitly;
				// silently accepting it would make removal meaningless.
				return nil, fmt.Errorf("%w: event %d re-adds a blocked node", ErrInvalidLog, i)
			}
			members[e.SubjectID] = e.SubjectKey
		case store.EventRemove:
			delete(members, e.SubjectID)
		case store.EventBlock:
			blocked[e.SubjectID] = true
			delete(members, e.SubjectID)
		case store.EventUnblock:
			delete(blocked, e.SubjectID)
		default:
			return nil, fmt.Errorf("%w: event %d has unknown type %q", ErrInvalidLog, i, e.Type)
		}
	}
	return members, nil
}

// IsMember reports whether nodeID belongs to the verified set.
func (m Members) IsMember(nodeID string) bool {
	_, ok := m[nodeID]
	return ok
}
