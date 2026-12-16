// Package clusterinfo builds the cluster-wide view the console shows.
//
// Every node answers for itself: the view is assembled by asking each member,
// never by letting one node speak for another.
package clusterinfo

import (
	"context"
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/names"
	"github.com/thinkingl/remote_anything_anywhere/internal/peeraddrs"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

const (
	// fetchTimeout bounds one peer's info exchange, relay wait included.
	fetchTimeout = 3 * time.Second
	// pushTTL bounds how long a pushed manifest is trusted.
	pushTTL = 30 * time.Second
)

// Link is one connection a node reports.
type Link struct {
	Peer identity.NodeID
	Mode string
}

// NodeInfo is one node as the console sees it.
type NodeInfo struct {
	NodeID identity.NodeID
	Alias  string
	// Name is the name the node calls itself.
	Name      string
	Current   bool
	Reachable bool
	Error     string
	Version   string
	OS        string
	Arch      string
	// Links are the connections this node reports to other nodes, used to
	// draw the topology. They are that node's own view, not our guess.
	Links []Link
	// Addrs are where the node says it listens.
	Addrs     []string
	Resources []resource.Manifest
}

// Aggregator collects node views with a short cache.
type Aggregator struct {
	ID       *identity.Identity
	Store    *store.Store
	Registry *resource.Registry
	// relay reaches members that cannot be dialled directly. It may be
	// configured or discovered; always read it through RelayAddr.

	// TTL bounds how stale a cached answer may be.
	TTL time.Duration
	// Version is this node's version, shown in its own entry.
	Version string
	// Addrs are this node's own listen addresses.
	Addrs []string

	mu     sync.Mutex
	cache  map[string]cached
	pushes map[string]pushEntry
	relay  string
}

// Pushed is what a node reported about itself.
type Pushed struct {
	Name    string
	Version string
	OS      string
	Arch    string
	Addrs   []string
}

type pushEntry struct {
	resources []resource.Manifest
	meta      Pushed
	at        time.Time
}

type cached struct {
	info NodeInfo
	at   time.Time
}

// New returns an aggregator.
func New(id *identity.Identity, st *store.Store, reg *resource.Registry, relay string) *Aggregator {
	return &Aggregator{
		ID: id, Store: st, Registry: reg, relay: relay, TTL: 5 * time.Second,
		cache: map[string]cached{}, pushes: map[string]pushEntry{},
	}
}

// Snapshot returns the local node plus every cluster member.
//
// A member that cannot be reached stays in the list with Reachable=false: an
// outage must look like an outage, not like a removal.
func (a *Aggregator) Snapshot(ctx context.Context) []NodeInfo {
	now := time.Now()
	out := []NodeInfo{{
		NodeID:    a.ID.ID,
		Name:      names.Load(a.Store).Node,
		Addrs:     a.Addrs,
		Version:   a.Version,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Current:   true,
		Reachable: true,
		Resources: a.Registry.Manifests(),
	}}

	peers, err := a.Store.ListPeers()
	if err != nil {
		return out
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })

	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for _, p := range peers {
		if p.Relation != store.RelationCluster {
			continue
		}
		wg.Add(1)
		go func(p store.Peer) {
			defer wg.Done()
			info := a.lookup(ctx, p, now)
			mu.Lock()
			out = append(out, info)
			mu.Unlock()
		}(p)
	}
	wg.Wait()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Current != out[j].Current {
			return out[i].Current
		}
		return out[i].NodeID < out[j].NodeID
	})
	return out
}

func (a *Aggregator) lookup(ctx context.Context, p store.Peer, now time.Time) NodeInfo {
	a.mu.Lock()
	c, ok := a.cache[p.NodeID.Raw()]
	a.mu.Unlock()
	if ok && now.Sub(c.at) < a.TTL {
		return c.info
	}

	info := NodeInfo{NodeID: p.NodeID, Alias: p.Alias}

	// A pushed manifest is how a node behind NAT stays visible: the relay
	// cannot dial it, but it can read what that node reported.
	a.mu.Lock()
	push, pushed := a.pushes[p.NodeID.Raw()]
	a.mu.Unlock()
	if pushed && now.Sub(push.at) < pushTTL {
		info.Reachable = true
		info.Resources = push.resources
		info.Name = push.meta.Name
		info.Version = push.meta.Version
		info.OS = push.meta.OS
		info.Arch = push.meta.Arch
		info.Addrs = push.meta.Addrs
		a.mu.Lock()
		a.cache[p.NodeID.Raw()] = cached{info: info, at: now}
		a.mu.Unlock()
		return info
	}

	info, err := a.fetchInto(ctx, p, info)
	if err != nil {
		info.Reachable = false
		info.Error = err.Error()
	} else {
		info.Reachable = true
	}
	// Failures are cached too, so an offline node does not cost a dial on
	// every poll.
	a.mu.Lock()
	a.cache[p.NodeID.Raw()] = cached{info: info, at: now}
	a.mu.Unlock()
	return info
}

// Push records a manifest a peer reported about itself.
func (a *Aggregator) Push(nodeID identity.NodeID, resources []resource.Manifest, meta Pushed) {
	a.mu.Lock()
	a.pushes[nodeID.Raw()] = pushEntry{resources: resources, meta: meta, at: time.Now()}
	a.mu.Unlock()
	// The pushed data is fresher than any cached failure.
	a.mu.Lock()
	delete(a.cache, nodeID.Raw())
	a.mu.Unlock()
}

// RelayAddr returns the relay in use, which may have been discovered.
func (a *Aggregator) RelayAddr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.relay
}

// SetRelayIfEmpty adopts a discovered relay address.
func (a *Aggregator) SetRelayIfEmpty(addr string) {
	if addr == "" {
		return
	}
	a.mu.Lock()
	if a.relay == "" {
		a.relay = addr
	}
	a.mu.Unlock()
}

func (a *Aggregator) fetchInto(ctx context.Context, p store.Peer, info NodeInfo) (NodeInfo, error) {
	// Bound the whole attempt: a relay fallback that waits for a pairing can
	// otherwise hold the console request open for tens of seconds per peer.
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	ctx = fctx

	link, err := a.dial(ctx, p)
	if err != nil {
		return info, err
	}
	defer link.Close()

	stream, err := link.OpenStream(ctx)
	if err != nil {
		return info, err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))

	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Info{Info: &raav1.InfoRequest{}},
	}); err != nil {
		return info, err
	}
	var reply raav1.InfoReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return info, err
	}
	if reply.GetNodeId() != p.NodeID.Raw() {
		return info, errors.New("clusterinfo: peer answered with another identity")
	}
	// Names travel with the info exchange, so a rename on one node reaches the
	// others the next time they ask. Last writer wins, settled by timestamp.
	_, _ = names.AdoptCluster(a.Store, reply.GetClusterName(), reply.GetClusterNameAt())

	// Discovering the public entry here means a node needs no --relay flag:
	// the first successful fetch tells it where the cluster's entry is.
	for _, r := range reply.GetResources() {
		if r.GetKind() == "net.public-entry" {
			if addr := r.GetParams()["addresses"]; addr != "" {
				a.SetRelayIfEmpty(strings.Split(addr, ",")[0])
			}
		}
	}

	out := make([]resource.Manifest, 0, len(reply.GetResources()))
	for _, r := range reply.GetResources() {
		out = append(out, resource.Manifest{
			ID:         r.GetId(),
			Kind:       r.GetKind(),
			Title:      r.GetTitle(),
			Visibility: resource.Visibility(r.GetVisibility()),
			Operations: r.GetOperations(),
			Params:     r.GetParams(),
		})
	}
	info.Name = reply.GetNodeName()
	peeraddrs.Remember(a.Store, p.NodeID, reply.GetAddrs())
	info.Version = reply.GetVersion()
	info.Addrs = reply.GetAddrs()
	info.OS = reply.GetGoos()
	info.Arch = reply.GetGoarch()
	info.Resources = out
	for _, l := range reply.GetLinks() {
		peer, err := identity.ParseNodeID(l.GetPeerId())
		if err != nil {
			continue
		}
		info.Links = append(info.Links, Link{Peer: peer, Mode: l.GetMode()})
	}
	return info, nil
}

func (a *Aggregator) dial(ctx context.Context, p store.Peer) (transport.Link, error) {
	var lastErr error
	if p.LastAddr != "" {
		dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		link, err := transport.Dial(dctx, p.LastAddr, a.ID)
		cancel()
		if err == nil {
			return link, nil
		}
		lastErr = err
	}
	if relay := a.RelayAddr(); relay != "" {
		link, err := transport.DialRelay(ctx, relay, a.ID, p.NodeID)
		if err == nil {
			return link, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no address known")
	}
	return nil, lastErr
}
