// Package policy decides whether one node may use one resource of another.
//
// It is deliberately separate from the resource layer: a resource implementation
// must never be able to widen access, so every decision is made here, before
// the resource is invoked.
package policy

import (
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// Reason explains a denial, coarsely. Precise reasons are a probing oracle.
type Reason string

const (
	Allowed       Reason = "allowed"
	DeniedUnknown Reason = "unknown peer"
	DeniedNoGrant Reason = "no grant"
	DeniedExpired Reason = "grant expired"
)

// Decision is the outcome of a check.
type Decision struct {
	Allowed bool
	Reason  Reason
}

// Check decides whether peer may use resourceID.
//
// Cluster members are allowed without a grant: same-user means one subject
// split across nodes, not a customer of one node. Friends need a grant, and
// the grant's expiry is enforced here rather than by the caller remembering to.
func Check(peer store.Peer, resourceID string, grant store.Grant, hasGrant bool, now time.Time) Decision {
	switch peer.Relation {
	case store.RelationCluster:
		return Decision{Allowed: true, Reason: Allowed}
	case store.RelationFriend:
		if !hasGrant || grant.ResourceID != resourceID || grant.PeerID != peer.NodeID {
			return Decision{Allowed: false, Reason: DeniedNoGrant}
		}
		if grant.ExpiresAt != 0 && !now.Before(time.UnixMicro(grant.ExpiresAt)) {
			return Decision{Allowed: false, Reason: DeniedExpired}
		}
		return Decision{Allowed: true, Reason: Allowed}
	default:
		return Decision{Allowed: false, Reason: DeniedUnknown}
	}
}
