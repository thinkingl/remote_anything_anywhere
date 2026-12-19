package relay

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

func testIDs(t *testing.T) (identity.NodeID, identity.NodeID) {
	t.Helper()
	// A sorts before B so side assignment is predictable.
	a := identity.NodeID("aaaaaaaaaaaaaaaa")
	b := identity.NodeID("bbbbbbbbbbbbbbbb")
	return a, b
}

// waitServing blocks briefly so the hub has registered the stream before the
// next call arrives. Tests are about pairing rules, not scheduling.
func waitServing() { time.Sleep(20 * time.Millisecond) }

func TestRequestPairsWithOtherSidesWaiter(t *testing.T) {
	a, b := testIDs(t)
	hub := NewHub(Limits{PairWait: 2 * time.Second, Bytes: 1 << 20})

	ra, na := net.Pipe() // relay-end, node-end of A's stream
	rb, nb := net.Pipe() // relay-end, node-end of B's stream

	go func() { _ = hub.Serve(context.Background(), a, b, ra, true) }() // A pre-opens
	waitServing()
	done := make(chan error, 1)
	go func() { done <- hub.Serve(context.Background(), b, a, rb, false) }() // B requests

	// Bytes must flow both ways once paired.
	go func() { _, _ = na.Write([]byte("hello")) }()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(nb, buf); err != nil {
		t.Fatalf("B did not receive A's bytes: %v", err)
	}
	if string(buf) != "hello" {
		t.Fatalf("got %q", buf)
	}
	go func() { _, _ = nb.Write([]byte("world")) }()
	if _, err := io.ReadFull(na, buf); err != nil {
		t.Fatalf("A did not receive B's bytes: %v", err)
	}
	if string(buf) != "world" {
		t.Fatalf("got %q", buf)
	}
	_ = na.Close()
	_ = nb.Close()
	if err := <-done; err != nil {
		t.Fatalf("request failed: %v", err)
	}
}

func TestOwnSidesWaiterIsNotPairedWithOwnRequest(t *testing.T) {
	a, b := testIDs(t)
	hub := NewHub(Limits{PairWait: 250 * time.Millisecond, Bytes: 1 << 20})

	ra, na := net.Pipe() // A's waiter
	rb, nb := net.Pipe() // A's request (same side)
	defer na.Close()
	defer nb.Close()

	waiterDone := make(chan error, 1)
	go func() { waiterDone <- hub.Serve(context.Background(), a, b, ra, true) }()
	waitServing()

	// A request from the same node must not consume its own standby: that
	// would pair A with itself and leave the real peer nowhere to join.
	err := hub.Serve(context.Background(), a, b, rb, false)
	if err == nil {
		t.Fatal("A's request paired with A's own waiter")
	}
	// The waiter is still usable: it should still be open and waiting, not
	// closed by a self-pairing.
	select {
	case werr := <-waiterDone:
		t.Fatalf("waiter ended early: %v", werr)
	default:
	}

	// B's request can now use A's waiter.
	rb2, nb2 := net.Pipe()
	rdone := make(chan error, 1)
	go func() { rdone <- hub.Serve(context.Background(), b, a, rb2, false) }()
	go func() { _, _ = nb2.Write([]byte("ping!")) }()
	buf := make([]byte, 5)
	_ = na.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(na, buf); err != nil {
		t.Fatalf("A's waiter was not usable after the same-side request: %v", err)
	}
	_ = nb2.Close()
	_ = na.Close()
	<-rdone
}

func TestWaitersDoNotPairWithEachOther(t *testing.T) {
	a, b := testIDs(t)
	hub := NewHub(Limits{PairWait: 120 * time.Millisecond, Bytes: 1 << 20})

	ra, na := net.Pipe()
	rb, nb := net.Pipe()
	defer na.Close()
	defer nb.Close()

	done := make(chan error, 2)
	go func() { done <- hub.Serve(context.Background(), a, b, ra, true) }()
	waitServing()
	go func() { done <- hub.Serve(context.Background(), b, a, rb, true) }()

	// Neither is a request, so both should expire.
	for i := 0; i < 2; i++ {
		if err := <-done; err == nil {
			t.Fatal("two waiting streams paired with each other")
		}
	}
}

func TestSeveralWaitersQueueWithoutReplacingEachOther(t *testing.T) {
	a, b := testIDs(t)
	hub := NewHub(Limits{PairWait: 2 * time.Second, Bytes: 1 << 20})

	// Two requests from B should find two distinct waiters from A.
	waiterDone := make(chan error, 2)
	var nodeEnds []net.Conn
	for i := 0; i < 2; i++ {
		r, n := net.Pipe()
		nodeEnds = append(nodeEnds, n)
		go func(s net.Conn) { waiterDone <- hub.Serve(context.Background(), a, b, s, true) }(r)
	}
	waitServing()

	reqDone := make(chan error, 2)
	for i := 0; i < 2; i++ {
		r, n := net.Pipe()
		go func(s net.Conn) { reqDone <- hub.Serve(context.Background(), b, a, s, false) }(r)
		go func() { _, _ = n.Write([]byte("abcd")) }()
	}
	for i := 0; i < 2; i++ {
		_ = nodeEnds[i].SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 4)
		if _, err := io.ReadFull(nodeEnds[i], buf); err != nil {
			t.Fatalf("waiter %d never got paired: %v", i, err)
		}
	}
	for _, n := range nodeEnds {
		_ = n.Close()
	}
}
