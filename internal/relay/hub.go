// Package relay carries bytes between two peers that cannot reach each other.
//
// It is deliberately dumb: pair two streams and copy between them. The peers
// run their own end-to-end QUIC connection through those bytes, so the relay
// never holds a session key and cannot read what it forwards.
package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/diag"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// DefaultLimits bound what one peer can relay for another.
type Limits struct {
	// PairWait is how long the first stream waits for its partner.
	PairWait time.Duration
	// Bytes is the per-session byte cap in both directions combined.
	Bytes int64
}

// DefaultLimits are conservative on purpose: a relay that is unlimited by
// default becomes a public exit.
var DefaultLimits = Limits{
	PairWait: 30 * time.Second,
	Bytes:    1 << 30, // 1 GiB
}

type exchange struct {
	peerCh chan transport.Stream
	done   chan struct{}
	// self is the node that is waiting. A second stream from the same node is
	// not a partner: it means the first one went stale.
	self    identity.NodeID
	abandon chan struct{}
}

// Hub pairs relay streams and forwards bytes between them.
type Hub struct {
	mu       sync.Mutex
	waiting  map[string]*exchange
	limits   Limits
	OnReject func(error)
}

// NewHub returns a hub with the given limits.
func NewHub(l Limits) *Hub {
	if l.PairWait <= 0 {
		l.PairWait = DefaultLimits.PairWait
	}
	if l.Bytes <= 0 {
		l.Bytes = DefaultLimits.Bytes
	}
	return &Hub{waiting: map[string]*exchange{}, limits: l}
}

// Serve registers stream for the pair (self, peer) and blocks until the
// exchange finishes.
//
// Whichever side arrives second hands its stream to the first and waits for
// the forwarding to complete; both handlers return only when the session is
// over, so neither closes a stream that is still carrying data.
func (h *Hub) Serve(ctx context.Context, self, peer identity.NodeID, stream transport.Stream) error {
	key := pairKey(self, peer)

	h.mu.Lock()
	ex, ok := h.waiting[key]
	if ok {
		if ex.self == self {
			// Same node twice: the waiting stream is stale. Replace it rather
			// than pair a node with itself.
			delete(h.waiting, key)
			close(ex.abandon)
			ok = false
		} else {
			delete(h.waiting, key)
			h.mu.Unlock()
			diag.Add("relay", peer.Raw(), "paired with "+self.Raw(), nil)
			ex.peerCh <- stream
			select {
			case <-ex.done:
			case <-ctx.Done():
			}
			return nil
		}
	}
	if !ok {
		ex = &exchange{
			peerCh:  make(chan transport.Stream, 1),
			done:    make(chan struct{}),
			self:    self,
			abandon: make(chan struct{}),
		}
		h.waiting[key] = ex
	}
	h.mu.Unlock()

	var other transport.Stream
	select {
	case other = <-ex.peerCh:
	case <-time.After(h.limits.PairWait):
		h.mu.Lock()
		delete(h.waiting, key)
		h.mu.Unlock()
		diag.Add("relay", peer.Raw(), "waiting timed out", nil)
		return fmt.Errorf("relay: no peer arrived for %s within %s", peer, h.limits.PairWait)
	case <-ex.abandon:
		_ = stream.Close()
		return fmt.Errorf("relay: waiting stream for %s was replaced", peer)
	case <-ctx.Done():
		h.mu.Lock()
		delete(h.waiting, key)
		h.mu.Unlock()
		return ctx.Err()
	}

	defer close(ex.done)
	h.forward(stream, other)
	return nil
}

// forward copies in both directions until either side ends or the byte cap is
// reached.
func (h *Hub) forward(a, b transport.Stream) {
	var wg sync.WaitGroup
	wg.Add(2)

	copyDir := func(dst, src transport.Stream) {
		defer wg.Done()
		// A single counter would race; each direction gets its own budget and
		// the hub cap is the sum enforced by halving it per direction.
		limit := h.limits.Bytes / 2
		_, _ = io.Copy(dst, io.LimitReader(src, limit))
		// Closing the destination unblocks the other direction.
		_ = dst.Close()
	}

	go copyDir(a, b)
	go copyDir(b, a)
	wg.Wait()

	_ = a.Close()
	_ = b.Close()
}

// pairKey is order-independent so both sides agree which exchange they belong
// to without having to coordinate.
func pairKey(a, b identity.NodeID) string {
	x, y := a.Raw(), b.Raw()
	if x > y {
		x, y = y, x
	}
	return x + "|" + y
}

// SortedPair is exported for tests.
func SortedPair(a, b identity.NodeID) (string, string) {
	ids := []string{a.Raw(), b.Raw()}
	sort.Strings(ids)
	return ids[0], ids[1]
}

// ErrNotPaired is returned when a peer asks for a relay to itself.
var ErrNotPaired = errors.New("relay: cannot relay to self")
