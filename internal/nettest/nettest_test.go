package nettest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// A run whose links all fail must still report its probes and a populated
// summary. The summary is filled in a defer; with an unnamed return it was
// copied out before that ran, giving a result with probes but zero sent.
func TestSummaryIsFilledIn(t *testing.T) {
	res := Run(context.Background(), Options{Count: 3, Interval: time.Millisecond}, func(context.Context) (transport.Link, error) {
		return nil, errors.New("no route")
	})
	if res.Sent != 3 || res.LinkFail != 3 {
		t.Fatalf("sent=%d linkFail=%d, want 3/3", res.Sent, res.LinkFail)
	}
	if len(res.Probes) != 3 {
		t.Fatalf("probes = %d", len(res.Probes))
	}
	if res.Finished.IsZero() {
		t.Fatal("finished time was not set")
	}
}
