// Package clusterinfo builds the cluster-wide view the console shows.
//
// Every node answers for itself: the view is assembled by asking each member,
// never by letting one node speak for another.
package clusterinfo

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// NodeInfo is one node as the console sees it.
type NodeInfo struct {
	NodeID    identity.NodeID
	Alias     string
	Current   bool
	Reachable bool
	Error     string
	Resources []resource.Manifest
}

// Aggregator collects node views with a short cache.
type Aggregator struct {
	ID       *identity.Identity
	Store    *store.Store
	Registry *resource.Registry
	// Relay reaches members that cannot be dialled directly.
	Relay string
	// TTL bounds how stale a cached answer may be.
	TTL time.Duration

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	info NodeInfo
	at   time.Time
}

// New returns an aggregator.
func New(id *identity.Identity, st *store.Store, reg *resource.Registry, relay string) *Aggregator {
	return &Aggregator{ID: id, Store: st, Registry: reg, Relay: relay, TTL: 5 * time.Second, cache: map[string]cached{}}
}

// Snapshot returns the local node plus every cluster member.
//
// A member that cannot be reached stays in the list with Reachable=false: an
// outage must look like an outage, not like a removal.
func (a *Aggregator) Snapshot(ctx context.Context) []NodeInfo {
	now := time.Now()
	out := []NodeInfo{{
		NodeID:    a.ID.ID,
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
	resources, err := a.fetch(ctx, p)
	if err != nil {
		info.Reachable = false
		info.Error = err.Error()
	} else {
		info.Reachable = true
		info.Resources = resources
	}
	// Failures are cached too, so an offline node does not cost a dial on
	// every poll.
	a.mu.Lock()
	a.cache[p.NodeID.Raw()] = cached{info: info, at: now}
	a.mu.Unlock()
	return info
}

func (a *Aggregator) fetch(ctx context.Context, p store.Peer) ([]resource.Manifest, error) {
	link, err := a.dial(ctx, p)
	if err != nil {
		return nil, err
	}
	defer link.Close()

	stream, err := link.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))

	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Info{Info: &raav1.InfoRequest{}},
	}); err != nil {
		return nil, err
	}
	var reply raav1.InfoReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return nil, err
	}
	if reply.GetNodeId() != p.NodeID.Raw() {
		return nil, errors.New("clusterinfo: peer answered with another identity")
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
	return out, nil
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
	if a.Relay != "" {
		link, err := transport.DialRelay(ctx, a.Relay, a.ID, p.NodeID)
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
