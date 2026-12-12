package resource

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// PublicEntry describes where this node can be reached from the internet.
//
// It is a declaration, not an endpoint to connect to: other nodes read it to
// learn which public address to use for relaying and signalling. That makes
// the public address a resource the operator configures, rather than a flag
// every other node has to be told about.
type PublicEntry struct {
	ID        string
	Addresses []string
	Roles     []string
}

// NewPublicEntry validates and builds the resource.
func NewPublicEntry(addresses, roles []string) (*PublicEntry, error) {
	clean := make([]string, 0, len(addresses))
	for _, a := range addresses {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !strings.Contains(a, ":") {
			return nil, fmt.Errorf("resource: public entry %q is not host:port", a)
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 {
		return nil, errors.New("resource: a public entry needs at least one address")
	}
	if len(roles) == 0 {
		roles = []string{"relay"}
	}
	return &PublicEntry{ID: "public-entry", Addresses: clean, Roles: roles}, nil
}

// Kind implements Resource.
func (p *PublicEntry) Kind() string { return "net.public-entry" }

// Describe implements Resource.
func (p *PublicEntry) Describe() Manifest {
	return Manifest{
		ID:         p.ID,
		Kind:       p.Kind(),
		Title:      "Public entry",
		Visibility: VisiblePeers,
		Operations: p.Roles,
		Params: map[string]string{
			"addresses": strings.Join(p.Addresses, ","),
			"roles":     strings.Join(p.Roles, ","),
		},
	}
}

// Serve implements Resource. A public entry is never invoked.
func (p *PublicEntry) Serve(ctx context.Context, sess *Session) error {
	return errors.New("resource: a public entry is a declaration, not an operation")
}
