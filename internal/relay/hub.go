// Package relay carries bytes between two peers that cannot reach each other.
//
// It is deliberately dumb: pair two streams and copy between them. The peers
// run their own end-to-end QUIC connection through those bytes, so the relay
// never holds a session key and cannot read what it forwards.
//
// Pairing distinguishes two kinds of stream. A request is a live attempt to
// reach someone; a waiter is a standby stream a node pre-opened so a request
// from any peer finds one immediately. A request pairs with a waiter from the
// other side -- never with a waiter from its own side, and waiters never pair
// with each other. Without that distinction a node's own standbys would be
// consumed pairing with each other, or would displace the very request that
// needed them.
package relay

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/diag"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// DefaultLimits bound what one node can relay for another.
type Limits struct {
	// PairWait is how long a request waits for a waiter from the other side.
	// A waiter stays usable for twice that before it is presumed stale.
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

// waiter is a standby stream from one side, waiting for a request from the
// other.
type waiter struct {
	stream  transport.Stream
	paired  chan transport.Stream
	done    chan struct{} // closed when forwarding ends
	current bool
}

// request is a live attempt, waiting for a waiter from the other side.
type request struct {
	stream transport.Stream
	paired chan transport.Stream
	done   chan struct{}
}

// queues holds, per unordered pair, the waiters and requests of each side.
type queues struct {
	waiters  [2][]*waiter
	requests [2][]*request
}

func (q *queues) empty() bool {
	for i := 0; i < 2; i++ {
		if len(q.waiters[i]) > 0 || len(q.requests[i]) > 0 {
			return false
		}
	}
	return true
}

func popWaiter(list []*waiter) (*waiter, []*waiter) {
	for len(list) > 0 {
		w := list[0]
		list = list[1:]
		if w.current {
			return w, list
		}
	}
	return nil, nil
}

func popRequest(list []*request) (*request, []*request) {
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], list[1:]
}

// Hub pairs relay streams and forwards bytes between them.
type Hub struct {
	mu       sync.Mutex
	waiting  map[string]*queues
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
	return &Hub{waiting: map[string]*queues{}, limits: l}
}

// Serve runs one side of a pairing.
//
// A waiting stream is queued and paired with the next request from the other
// side. A request is paired with the oldest waiter from the other side; if
// there is none it waits briefly for one to appear.
func (h *Hub) Serve(ctx context.Context, self, peer identity.NodeID, stream transport.Stream, waiting bool) error {
	key := pairKey(self, peer)
	side := 0
	if self.Raw() > peer.Raw() {
		side = 1
	}
	other := 1 - side

	if waiting {
		return h.serveWaiter(ctx, key, side, other, self, peer, stream)
	}
	return h.serveRequest(ctx, key, side, other, self, peer, stream)
}

func (h *Hub) serveWaiter(ctx context.Context, key string, side, other int, self, peer identity.NodeID, stream transport.Stream) error {
	h.mu.Lock()
	q := h.q(key)
	req, rest := popRequest(q.requests[other])
	q.requests[other] = rest
	h.mu.Unlock()

	if req != nil {
		// The request arrived first and is waiting for us.
		req.paired <- stream
		select {
		case <-req.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}

	w := &waiter{stream: stream, paired: make(chan transport.Stream, 1), done: make(chan struct{}), current: true}
	h.mu.Lock()
	q = h.q(key)
	q.waiters[side] = append(q.waiters[side], w)
	h.mu.Unlock()
	diag.Add("relay", peer.Raw(), "waiting", nil)

	select {
	case partner := <-w.paired:
		defer close(w.done)
		diag.Add("relay", peer.Raw(), "paired with "+self.Raw(), nil)
		h.forward(stream, partner)
		return nil
	case <-time.After(waiterTTL(h.limits)):
		h.removeWaiter(key, side, w)
		_ = stream.Close()
		diag.Add("relay", peer.Raw(), "waiting expired", nil)
		return fmt.Errorf("relay: no request arrived for %s within %s", self, waiterTTL(h.limits))
	case <-ctx.Done():
		h.removeWaiter(key, side, w)
		return ctx.Err()
	}
}

func (h *Hub) serveRequest(ctx context.Context, key string, side, other int, self, peer identity.NodeID, stream transport.Stream) error {
	h.mu.Lock()
	q := h.q(key)
	w, rest := popWaiter(q.waiters[other])
	q.waiters[other] = rest
	h.mu.Unlock()

	if w != nil {
		select {
		case w.paired <- stream:
		case <-w.done:
			// The waiter gave up between being popped and receiving us.
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-w.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	r := &request{stream: stream, paired: make(chan transport.Stream, 1), done: make(chan struct{})}
	h.mu.Lock()
	q = h.q(key)
	q.requests[side] = append(q.requests[side], r)
	h.mu.Unlock()

	select {
	case partner := <-r.paired:
		defer close(r.done)
		diag.Add("relay", peer.Raw(), "request paired with "+self.Raw(), nil)
		h.forward(stream, partner)
		return nil
	case <-time.After(h.limits.PairWait):
		h.removeRequest(key, side, r)
		return fmt.Errorf("relay: no waiter arrived for %s within %s", peer, h.limits.PairWait)
	case <-ctx.Done():
		h.removeRequest(key, side, r)
		return ctx.Err()
	}
}

func (h *Hub) q(key string) *queues {
	q, ok := h.waiting[key]
	if !ok {
		q = &queues{}
		h.waiting[key] = q
	}
	return q
}

func (h *Hub) removeWaiter(key string, side int, w *waiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	q, ok := h.waiting[key]
	if !ok {
		return
	}
	out := q.waiters[side][:0]
	for _, x := range q.waiters[side] {
		if x != w {
			out = append(out, x)
		}
	}
	q.waiters[side] = out
	if q.empty() {
		delete(h.waiting, key)
	}
}

func (h *Hub) removeRequest(key string, side int, r *request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	q, ok := h.waiting[key]
	if !ok {
		return
	}
	out := q.requests[side][:0]
	for _, x := range q.requests[side] {
		if x != r {
			out = append(out, x)
		}
	}
	q.requests[side] = out
	if q.empty() {
		delete(h.waiting, key)
	}
}

// waiterTTL is how long a standby stream stays usable. It outlives one
// request's patience: a standby that expires at the same moment a request
// gives up would be gone exactly when the next one arrives.
func waiterTTL(l Limits) time.Duration { return 2 * l.PairWait }

// forward copies in both directions until either side ends or the byte cap is
// reached.
func (h *Hub) forward(a, b transport.Stream) {
	var wg sync.WaitGroup
	wg.Add(2)

	copyDir := func(dst, src transport.Stream) {
		defer wg.Done()
		limit := h.limits.Bytes / 2
		_, _ = io.Copy(dst, io.LimitReader(src, limit))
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
