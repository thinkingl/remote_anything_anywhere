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
	"net"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"
	"github.com/thinkingl/remote_anything_anywhere/internal/clusterinfo"
	"github.com/thinkingl/remote_anything_anywhere/internal/diag"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/names"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/pairing"
	"github.com/thinkingl/remote_anything_anywhere/internal/peeraddrs"
	"github.com/thinkingl/remote_anything_anywhere/internal/peersync"
	"github.com/thinkingl/remote_anything_anywhere/internal/policy"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/relay"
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

	// punch tracks where each peer appears to come from, so two NATed nodes
	// can find each other through this one.
	punch punchRegistry

	// Pairing handles invite-based pairing on the node's own listener, so a
	// new node can join without stopping the service.
	Pairing *pairing.Manager

	// Version, DataDir and Unit describe this deployment: what it runs, where
	// it may stage artifacts, and what service to restart after an upgrade.
	Version string
	DataDir string
	Unit    string
	// Addrs are where this node listens, reported so a view can show an
	// address instead of only an identity.
	Addrs []string

	// Collector receives manifests that peers push to this node. It is how a
	// node the relay cannot dial still appears in the cluster view.
	Collector *clusterinfo.Aggregator

	linksMu   sync.Mutex
	relayHub  *relay.Hub
	relayOnce sync.Once

	// links holds live connections to peers, keyed by node id.
	//
	// A peer may have several at once (a long-lived control connection, short
	// pushes, relay pairings). Keeping a list rather than one slot is what
	// stops a short connection from taking the place of a long one: the long
	// connection is only ever removed by its own close, not by someone else's.
	links map[string][]transport.Link
	// control marks the connection a peer declared persistent. It is preferred
	// when opening a stream, so a durable channel is not left to win a race
	// against short-lived ones.
	control map[string]transport.Link
}

// relay returns the hub, creating it on first use.
func (a *Agent) relay() *relay.Hub {
	a.relayOnce.Do(func() { a.relayHub = relay.NewHub(relay.DefaultLimits) })
	return a.relayHub
}

// punchRegistry remembers the address each node connects from.
//
// It only ever holds addresses the signaler observed itself, never strings a
// peer supplied: a peer could otherwise lie about where it is.
type punchRegistry struct {
	mu      sync.Mutex
	addrs   map[string]net.Addr
	waiters map[string][]chan net.Addr
}

func (r *punchRegistry) register(id string, addr net.Addr) {
	r.mu.Lock()
	if r.addrs == nil {
		r.addrs = map[string]net.Addr{}
	}
	r.addrs[id] = addr
	waiters := r.waiters[id]
	delete(r.waiters, id)
	r.mu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- addr:
		default:
		}
	}
}

func (r *punchRegistry) lookup(id string) (net.Addr, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	addr, ok := r.addrs[id]
	return addr, ok
}

func (r *punchRegistry) wait(id string) chan net.Addr {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiters == nil {
		r.waiters = map[string][]chan net.Addr{}
	}
	ch := make(chan net.Addr, 1)
	r.waiters[id] = append(r.waiters[id], ch)
	return ch
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// HandleLink serves streams on one link until it closes.
//
// A TCP link carries exactly one stream, so the wait group matters: closing the
// link before its handler finishes would truncate the response.
func (a *Agent) HandleLink(ctx context.Context, link transport.Link) {
	peer := link.PeerInfo().NodeID.Raw()
	a.rememberLink(peer, link)
	defer a.forgetLink(peer, link)
	defer link.Close()
	diag.Add("link", peer, "up mode="+link.Mode(), nil)
	defer diag.Add("link", peer, "down", nil)

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		stream, err := link.AcceptStream(ctx)
		if err != nil {
			if os.Getenv("RAA_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "links: peer %s link closed: %v\n", peer, err)
			}
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.handleStream(ctx, link, stream)
		}()
	}
}

func (a *Agent) handleStream(ctx context.Context, link transport.Link, stream transport.Stream) {
	defer stream.Close()
	peerID := link.PeerInfo().NodeID

	var opener raav1.StreamOpen
	if err := wire.ReadFrame(stream, &opener); err != nil {
		return // the peer went away mid-request; nothing to report to
	}

	if req := opener.GetClusterSync(); req != nil {
		a.handleClusterSync(ctx, stream, req)
		return
	}
	if req := opener.GetPunch(); req != nil {
		a.handlePunch(ctx, link, stream, req)
		return
	}
	if req := opener.GetRelay(); req != nil {
		a.handleRelay(ctx, link, stream, req)
		return
	}
	if opener.GetControl() != nil {
		// The peer says this connection is its persistent channel. Hold the
		// stream open so the marking lives exactly as long as the channel.
		a.markControl(peerID.Raw(), link)
		defer a.unmarkControl(peerID.Raw(), link)
		// Block until the peer closes the stream, which happens when its
		// connection goes away. Waiting on the server context instead would
		// never release the marking and would keep the link's handlers alive.
		var one [1]byte
		_, _ = stream.Read(one[:])
		return
	}
	if req := opener.GetCommand(); req != nil {
		a.handleCommand(ctx, link, stream, req)
		return
	}
	if req := opener.GetPing(); req != nil {
		_ = wire.WriteFrame(stream, &raav1.Pong{
			Seq: req.GetSeq(), SentNs: req.GetSentNs(), RecvNs: time.Now().UnixNano(),
		})
		return
	}
	if opener.GetInfo() != nil {
		a.handleInfo(stream)
		return
	}
	if req := opener.GetManage(); req != nil {
		a.handleManage(ctx, link, stream, req)
		return
	}
	if push := opener.GetPush(); push != nil {
		a.handleInfoPush(link, stream, push)
		return
	}
	if req := opener.GetPair(); req != nil {
		if a.Pairing == nil {
			_ = wire.WriteFrame(stream, &raav1.PairResult{Ok: false, Reason: "pairing is not enabled"})
			return
		}
		a.Pairing.Handle(ctx, link, stream, req)
		return
	}
	open := opener.GetResource()
	if open == nil {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: "unknown request"})
		return
	}

	res, sess, err := a.authorize(peerID, open)
	if err != nil {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: err.Error()})
		a.record(peerID, open.GetResourceId(), "denied", err.Error())
		return
	}
	if err := wire.WriteFrame(stream, &raav1.ResourceReply{Ok: true}); err != nil {
		return
	}

	if open.GetRaw() {
		// Raw resources own the stream until they are done; there is no
		// result frame, because a proxied connection has no message boundary.
		sess.In = stream
		sess.Out = stream
		err = res.Serve(ctx, sess)
		if err != nil {
			a.record(peerID, open.GetResourceId(), "error", err.Error())
		} else {
			a.record(peerID, open.GetResourceId(), "ok", open.GetOp())
		}
		return
	}

	sess.In = stream
	sess.Out = &frameWriter{w: stream}
	err = res.Serve(ctx, sess)
	end := &raav1.ResourceFrame{End: true}
	if err != nil {
		end.Error = err.Error()
		a.record(peerID, open.GetResourceId(), "error", err.Error())
	} else {
		a.record(peerID, open.GetResourceId(), "ok", open.GetOp())
	}
	_ = wire.WriteFrame(stream, end)
}

// rememberLink keeps the newest connection to a peer.
func (a *Agent) rememberLink(peer string, link transport.Link) {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	if a.links == nil {
		a.links = map[string][]transport.Link{}
	}
	for _, existing := range a.links[peer] {
		if existing == link {
			return
		}
	}
	a.links[peer] = append(a.links[peer], link)
	if os.Getenv("RAA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "links: registered %s (holding %d)\n", peer, len(a.links[peer]))
	}
}

func (a *Agent) forgetLink(peer string, link transport.Link) {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	list := a.links[peer]
	for i, existing := range list {
		if existing == link {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(a.links, peer)
		return
	}
	a.links[peer] = list
}

// OpenTo returns a live connection to a peer, or nil when there is none.
//
// This is how the relay reaches a node behind NAT: the node dialled in, so the
// connection exists, and its direction does not restrict who may open streams.
func (a *Agent) OpenTo(peer identity.NodeID) transport.Link {
	candidates := a.Candidates(peer)
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

// Candidates returns every live connection to a peer, newest last.
//
// Callers that need a connection should try each in turn: a link can be
// half-closed without the agent having processed the close yet, and one dead
// candidate must not make an online node look offline.
func (a *Agent) Candidates(peer identity.NodeID) []transport.Link {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	list := a.links[peer.Raw()]
	out := make([]transport.Link, 0, len(list))
	if ctrl, ok := a.control[peer.Raw()]; ok {
		out = append(out, ctrl)
	}
	for _, link := range list {
		if link != a.control[peer.Raw()] {
			out = append(out, link)
		}
	}
	// Order by what a request should prefer: the persistent channel, then a
	// direct connection, then a relay. Stable within each class.
	sort.SliceStable(out, func(i, j int) bool {
		return linkRank(out[i]) < linkRank(out[j])
	})
	if os.Getenv("RAA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "links: lookup %s -> %d candidates\n", peer, len(out))
	}
	return out
}

// Links reports how many peers are currently connected.
func (a *Agent) Links() int {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	return len(a.links)
}

// linkRank orders link kinds by preference.
func linkRank(link transport.Link) int {
	if link == nil {
		return 3
	}
	switch link.Mode() {
	case "relay":
		return 2
	default:
		return 1
	}
}

// markControl records the connection a peer declared persistent.
func (a *Agent) markControl(peer string, link transport.Link) {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	if a.control == nil {
		a.control = map[string]transport.Link{}
	}
	a.control[peer] = link
}

func (a *Agent) unmarkControl(peer string, link transport.Link) {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	if a.control[peer] == link {
		delete(a.control, peer)
	}
}

// handleRelay pairs two peers and forwards opaque bytes between them.
//
// The relay only carries what the peers' own QUIC connection produces, so it
// holds no session key and cannot read the traffic. It refuses to relay for
// peers it does not know, so an open relay cannot be turned into a public exit
// by a stranger.
func (a *Agent) handleRelay(ctx context.Context, link transport.Link, stream transport.Stream, req *raav1.RelayOpen) {
	self := link.PeerInfo().NodeID
	targetID, err := identity.ParseNodeID(req.GetPeerId())
	if err != nil || targetID == self {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: "invalid relay target"})
		return
	}

	if _, err := a.Node.Store.GetPeer(self); err != nil {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: "unknown peer"})
		return
	}
	if _, err := a.Node.Store.GetPeer(targetID); err != nil {
		_ = wire.WriteFrame(stream, &raav1.ResourceReply{Ok: false, Error: "unknown relay target"})
		return
	}

	// No further framing: everything after this point is opaque relayed bytes.
	if err := a.relay().Serve(ctx, self, targetID, stream, req.GetWaiting()); err != nil {
		a.record(self, "net.data", "error", err.Error())
		return
	}
	a.record(self, "net.data", "ok", targetID.Raw())
}

// LinksSnapshot reports peer id → mode for the console's topology.
func (a *Agent) LinksSnapshot() map[string]string {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	out := make(map[string]string, len(a.links))
	for peer, list := range a.links {
		if len(list) > 0 {
			out[peer] = list[0].Mode()
		}
	}
	return out
}

// linkReports describes this node's live links, for the topology view.
func (a *Agent) linkReports() []*raav1.LinkInfo {
	a.linksMu.Lock()
	defer a.linksMu.Unlock()
	out := make([]*raav1.LinkInfo, 0, len(a.links))
	for peer, list := range a.links {
		if len(list) == 0 {
			continue
		}
		out = append(out, &raav1.LinkInfo{PeerId: peer, Mode: list[0].Mode()})
	}
	return out
}

// handleInfoPush stores a manifest a peer reported about itself.
func (a *Agent) handleInfoPush(link transport.Link, stream transport.Stream, push *raav1.InfoPush) {
	if a.Collector == nil {
		return
	}
	peer := link.PeerInfo().NodeID
	if push.GetNodeId() != peer.Raw() {
		// A peer may only describe itself.
		return
	}
	if _, err := a.Node.Store.GetPeer(peer); err != nil {
		return
	}
	out := make([]resource.Manifest, 0, len(push.GetResources()))
	for _, r := range push.GetResources() {
		out = append(out, resource.Manifest{
			ID: r.GetId(), Kind: r.GetKind(), Title: r.GetTitle(),
			Visibility: resource.Visibility(r.GetVisibility()),
			Operations: r.GetOperations(), Params: r.GetParams(),
		})
	}
	if os.Getenv("RAA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "push: received from %s (%d resources)\n", peer, len(out))
	}
	// Adopt a cluster name only when it is newer than ours; a rename made on
	// one node should reach the others, but two nodes must not fight over it.
	if _, err := names.AdoptCluster(a.Node.Store, push.GetClusterName(), push.GetClusterNameAt()); err != nil {
		return
	}
	peeraddrs.Remember(a.Node.Store, peer, push.GetAddrs())
	a.Collector.Push(peer, out, clusterinfo.Pushed{
		Name: push.GetNodeName(), Version: push.GetVersion(),
		OS: push.GetGoos(), Arch: push.GetGoarch(), Addrs: push.GetAddrs(),
	})
	// Acknowledge, so the sender can be sure the write landed before it
	// closes the connection.
	_ = wire.WriteFrame(stream, &raav1.InfoReply{NodeId: a.Node.ID.ID.Raw()})
}

// handleInfo answers a peer's request for this node's resource manifest.
//
// It returns the same filtered description a manifest exchange would: ids,
// kinds and titles, never local paths or ports.
func (a *Agent) handleInfo(stream transport.Stream) {
	names := names.Load(a.Node.Store)
	links := a.linkReports()
	reply := &raav1.InfoReply{
		Links:         links,
		Addrs:         a.Addrs,
		NodeId:        a.Node.ID.ID.Raw(),
		Version:       a.Version,
		Goos:          runtime.GOOS,
		Goarch:        runtime.GOARCH,
		NodeName:      names.Node,
		ClusterName:   names.Cluster,
		ClusterNameAt: names.ClusterAt,
	}
	for _, m := range a.Registry.Manifests() {
		reply.Resources = append(reply.Resources, &raav1.InfoResource{
			Id:         m.ID,
			Kind:       m.Kind,
			Title:      m.Title,
			Visibility: string(m.Visibility),
			Operations: m.Operations,
			Params:     m.Params,
		})
	}
	_ = wire.WriteFrame(stream, reply)
}

// handlePunch answers a hole-punching lookup with the address this node sees
// for the requested peer.
//
// The lookup blocks until the target registers, because the point is for two
// nodes to learn each other's address at roughly the same moment: that is what
// makes the simultaneous dial work.
func (a *Agent) handlePunch(ctx context.Context, link transport.Link, stream transport.Stream, req *raav1.PunchRegister) {
	self := link.PeerInfo().NodeID.Raw()
	if os.Getenv("RAA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "punch register: %s seen at %s (target %s)\n", self, link.RemoteAddr(), req.GetTargetId())
	}
	a.punch.register(self, link.RemoteAddr())

	target := req.GetTargetId()
	addr, ok := a.punch.lookup(target)
	if !ok {
		select {
		case addr = <-a.punch.wait(target):
		case <-time.After(punchLookupTimeout):
			_ = wire.WriteFrame(stream, &raav1.PunchPeer{})
			return
		case <-ctx.Done():
			return
		}
	}
	_ = wire.WriteFrame(stream, &raav1.PunchPeer{Address: addr.String()})
}

const punchLookupTimeout = 30 * time.Second

// handleClusterSync merges the peer's membership log and answers with ours.
//
// Both directions matter: the caller learns members it was missing, and we
// learn members we were missing, in one round trip with no broadcast.
func (a *Agent) handleClusterSync(ctx context.Context, stream interface {
	Write([]byte) (int, error)
}, req *raav1.ClusterSyncRequest) {
	respond := func(resp *raav1.ClusterSyncResponse) {
		_ = wire.WriteFrame(stream, resp)
	}

	if req.GetClusterId() != a.Node.ClusterID {
		respond(&raav1.ClusterSyncResponse{Error: "different cluster"})
		return
	}

	events := make([]store.ClusterEvent, 0, len(req.GetEvents()))
	for _, e := range req.GetEvents() {
		events = append(events, store.ClusterEvent{
			ClusterID:  e.GetClusterId(),
			Seq:        e.GetSeq(),
			Type:       store.EventType(e.GetType()),
			SubjectID:  e.GetSubjectId(),
			SubjectKey: e.GetSubjectKey(),
			ByID:       e.GetById(),
			ByKey:      e.GetByKey(),
			Sig:        e.GetSig(),
			TS:         e.GetTs(),
		})
	}

	members, err := cluster.Verify(events)
	if err != nil {
		respond(&raav1.ClusterSyncResponse{Error: "invalid log"})
		return
	}
	if err := a.Node.Store.InsertClusterEvents(events); err != nil {
		respond(&raav1.ClusterSyncResponse{Error: "storage error"})
		return
	}
	if err := peersync.RecordMembers(a.Node.Store, a.Node.ClusterID, members, a.Node.ID.ID); err != nil {
		respond(&raav1.ClusterSyncResponse{Error: "storage error"})
		return
	}

	own, err := a.Node.Store.ListClusterEvents(a.Node.ClusterID)
	if err != nil {
		respond(&raav1.ClusterSyncResponse{Error: "storage error"})
		return
	}
	resp := &raav1.ClusterSyncResponse{}
	for _, e := range own {
		resp.Events = append(resp.Events, &raav1.ClusterEvent{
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
	respond(resp)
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
