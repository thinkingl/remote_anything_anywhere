// Package resource defines what a node can offer another node and how a
// request reaches it.
//
// A resource never performs authorization: the caller resolves the peer's
// relation and grants first, then hands the resource a session that is already
// allowed. That split is deliberate, so no resource implementation can widen
// its own access.
package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Visibility controls who may see a resource in a manifest.
type Visibility string

const (
	// VisiblePeers is shown to any trusted peer.
	VisiblePeers Visibility = "peers"
	// VisibleGranted is shown only to peers holding a grant.
	VisibleGranted Visibility = "granted"
	// VisibleHidden never appears in a manifest.
	VisibleHidden Visibility = "hidden"
)

// Session is one authorized use of a resource.
type Session struct {
	Peer       identity.NodeID
	ResourceID string
	Operation  string
	Args       []byte
	// In and Out are the peer's byte stream. Framed resources read only the
	// request and write framed results; raw resources (TCP forwarding) use
	// both sides as an opaque pipe.
	In  io.Reader
	Out io.Writer
}

// Resource is one capability a node offers.
type Resource interface {
	// Kind is the stable type name, e.g. "fs.list".
	Kind() string
	// Describe returns the manifest entry, including what it exposes.
	Describe() Manifest
	// Serve runs one operation and writes its result to sess.Out.
	Serve(ctx context.Context, sess *Session) error
}

// Manifest is the public description of a resource.
//
// It deliberately carries no local paths or ports: a manifest is handed to
// untrusted peers, so it must describe capability without disclosing the
// machine underneath.
type Manifest struct {
	ID         string
	Kind       string
	Title      string
	Visibility Visibility
	Operations []string
	// Params carry public, non-sensitive metadata (addresses, roles). They
	// describe a resource; they never carry credentials or local paths.
	Params map[string]string
}

// ErrNotFound is returned for an unknown resource.
var ErrNotFound = errors.New("resource: not found")

// Registry holds this node's resources.
type Registry struct {
	mu        sync.RWMutex
	resources map[string]Resource
	order     []string
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{resources: make(map[string]Resource)}
}

// Register adds a resource. Registering the same id twice is an error: a
// silently replaced resource is a silently changed permission surface.
func (r *Registry) Register(res Resource) error {
	m := res.Describe()
	if m.ID == "" {
		return fmt.Errorf("resource: manifest has no id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.resources[m.ID]; exists {
		return fmt.Errorf("resource: %q is already registered", m.ID)
	}
	r.resources[m.ID] = res
	r.order = append(r.order, m.ID)
	return nil
}

// Replace installs a resource, replacing any with the same id.
//
// Only for resources the operator manages at runtime: registering twice stays
// an error, because a silently replaced resource is a silently changed
// permission surface.
func (r *Registry) Replace(res Resource) error {
	m := res.Describe()
	if m.ID == "" {
		return fmt.Errorf("resource: manifest has no id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.resources[m.ID]; !exists {
		r.order = append(r.order, m.ID)
	}
	r.resources[m.ID] = res
	return nil
}

// Remove drops a resource by id.
func (r *Registry) Remove(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.resources[id]; !ok {
		return false
	}
	delete(r.resources, id)
	for i, v := range r.order {
		if v == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return true
}

// Lookup returns a resource by id.
func (r *Registry) Lookup(id string) (Resource, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	res, ok := r.resources[id]
	return res, ok
}

// Manifests returns every manifest, sorted by id for stable output.
func (r *Registry) Manifests() []Manifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Manifest, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.resources[id].Describe())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ManifestsVisibleTo filters the manifests for one peer.
func (r *Registry) ManifestsVisibleTo(granted map[string]bool) []Manifest {
	all := r.Manifests()
	out := make([]Manifest, 0, len(all))
	for _, m := range all {
		switch m.Visibility {
		case VisiblePeers:
			out = append(out, m)
		case VisibleGranted:
			if granted[m.ID] {
				out = append(out, m)
			}
		}
	}
	return out
}
