// Package agent serves peer requests against this node's resources.
//
// Authorization happens here, once, before any resource runs: a resource is
// handed a session that has already been approved.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/policy"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// Agent answers resource requests on accepted connections.
type Agent struct {
	Node     *node.Node
	Registry *resource.Registry

	// Now is injected for tests; nil means time.Now.
	Now func() time.Time
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// HandleConn serves streams on one connection until it closes.
func (a *Agent) HandleConn(ctx context.Context, conn *transport.Conn) {
	defer conn.Close()
	for {
		stream, err := conn.QUIC().AcceptStream(ctx)
		if err != nil {
			return
		}
		go a.handleStream(ctx, conn, stream)
	}
}

func (a *Agent) handleStream(ctx context.Context, conn *transport.Conn, stream interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Close() error
}) {
	defer stream.Close()

	var open raav1.ResourceOpen
	if err := wire.ReadFrame(stream, &open); err != nil {
		return // the peer went away mid-request; nothing to report to
	}

	res, sess, err := a.authorize(conn.Peer.NodeID, &open)
	if err != nil {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: err.Error()})
		a.record(conn.Peer.NodeID, open.GetResourceId(), "denied", err.Error())
		return
	}
	if err := wire.WriteFrame(stream, &raav1.ResourceReply{Ok: true}); err != nil {
		return
	}

	sess.Out = &frameWriter{w: stream}
	err = res.Serve(ctx, sess)
	end := &raav1.ResourceFrame{End: true}
	if err != nil {
		end.Error = err.Error()
		a.record(conn.Peer.NodeID, open.GetResourceId(), "error", err.Error())
	} else {
		a.record(conn.Peer.NodeID, open.GetResourceId(), "ok", open.GetOp())
	}
	_ = wire.WriteFrame(stream, end)
}

func (a *Agent) authorize(peerID identity.NodeID, open *raav1.ResourceOpen) (resource.Resource, *resource.Session, error) {
	peer, err := a.Node.Store.GetPeer(peerID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("unknown peer")
		}
		return nil, nil, fmt.Errorf("policy check failed")
	}

	var (
		grant    store.Grant
		hasGrant bool
	)
	if peer.Relation == store.RelationFriend {
		grant, hasGrant, err = a.Node.Store.GetGrant(peerID, open.GetResourceId())
		if err != nil {
			return nil, nil, fmt.Errorf("policy check failed")
		}
	}
	decision := policy.Check(peer, open.GetResourceId(), grant, hasGrant, a.now())
	if !decision.Allowed {
		return nil, nil, fmt.Errorf("%s", decision.Reason)
	}

	res, ok := a.Registry.Lookup(open.GetResourceId())
	if !ok {
		return nil, nil, fmt.Errorf("no such resource")
	}
	return res, &resource.Session{
		Peer:       peerID,
		ResourceID: open.GetResourceId(),
		Operation:  open.GetOp(),
		Args:       open.GetArgs(),
	}, nil
}

// frameWriter splits a stream of writes into framed chunks.
//
// A single large write -- a directory listing, a file -- must not be assumed to
// fit in one frame, and a failing resource must still be able to send a final
// error frame.
type frameWriter struct {
	w io.Writer
}

// maxChunk keeps every frame comfortably below the wire limit.
const maxChunk = 32 << 10

func (f *frameWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
		if err := wire.WriteFrame(f.w, &raav1.ResourceFrame{Data: p[:n]}); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (a *Agent) record(peer identity.NodeID, resourceID, result, detail string) {
	_, _ = a.Node.Store.AppendAudit(store.AuditEntry{
		Actor:  peer.Raw(),
		Target: resourceID,
		Action: "resource.use",
		Result: result,
		Detail: fmt.Sprintf(`{"detail":%q}`, detail),
	})
}
