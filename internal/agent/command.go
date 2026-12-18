package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/nettest"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// handleCommand runs an instruction a cluster peer sent to this node.
//
// The node executes with its own identity and its own links, so a test can be
// ordered from one node and measured from another -- for example, ask the
// relay to probe a NATed node over the link that node keeps open.
func (a *Agent) handleCommand(ctx context.Context, link transport.Link, stream transport.Stream, cmd *raav1.Command) {
	peer := link.PeerInfo().NodeID
	p, err := a.Node.Store.GetPeer(peer)
	if err != nil || p.Relation != store.RelationCluster {
		_ = wire.WriteFrame(stream, &raav1.CommandResult{Ok: false, Error: "only cluster members may send commands"})
		return
	}

	switch cmd.GetOp() {
	case "ping":
		a.commandPing(ctx, stream, cmd.GetArgs())
	default:
		_ = wire.WriteFrame(stream, &raav1.CommandResult{Ok: false, Error: fmt.Sprintf("unknown command %q", cmd.GetOp())})
	}
}

func (a *Agent) commandPing(ctx context.Context, stream transport.Stream, raw []byte) {
	var req struct {
		Target     string `json:"target"`
		Via        string `json:"via"`
		Addr       string `json:"addr"`
		IntervalMs int    `json:"interval_ms"`
		TimeoutMs  int    `json:"timeout_ms"`
		DurationS  int    `json:"duration_s"`
		Count      int    `json:"count"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		_ = wire.WriteFrame(stream, &raav1.CommandResult{Ok: false, Error: "malformed args"})
		return
	}
	var target identity.NodeID
	if req.Target != "" {
		var err error
		if target, err = identity.ParseNodeID(req.Target); err != nil {
			_ = wire.WriteFrame(stream, &raav1.CommandResult{Ok: false, Error: "invalid target id"})
			return
		}
	}

	// Prefer a link this node already holds: a peer behind NAT can only be
	// reached on the connection it opened, and a live link is the path real
	// traffic would take.
	dial := func(c context.Context) (transport.Link, error) {
		if target != "" {
			if l := a.OpenTo(target); l != nil {
				return &sharedLink{Link: l}, nil
			}
		}
		dctx, cancel := context.WithTimeout(c, 12*time.Second)
		defer cancel()
		if req.Via != "" {
			return transport.DialRelay(dctx, req.Via, a.Node.ID, target)
		}
		if req.Addr != "" {
			return transport.DialWithRetryMode(dctx, req.Addr, a.Node.ID, transport.ModeAuto, 1)
		}
		return nil, fmt.Errorf("no link to target and no via/addr given")
	}

	opts := nettest.Options{
		Interval: time.Duration(req.IntervalMs) * time.Millisecond,
		Timeout:  time.Duration(req.TimeoutMs) * time.Millisecond,
		Duration: time.Duration(req.DurationS) * time.Second,
		Count:    req.Count,
	}
	if opts.Duration == 0 && opts.Count == 0 {
		opts.Duration = 10 * time.Second
	}
	res := nettest.Run(ctx, opts, dial)
	body, _ := json.Marshal(res)
	_ = wire.WriteFrame(stream, &raav1.CommandResult{Ok: true, Data: body})
}

// sharedLink wraps an agent-owned link so the probe can close it without
// closing the connection the node keeps for everything else.
type sharedLink struct {
	transport.Link
}

func (s *sharedLink) Close() error { return nil }
