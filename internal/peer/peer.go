// Package peer is the business-facing view of another node.
//
// Callers ask a peer to do something; they do not choose a link. Which
// connection carries a request is a transport concern: a node may be reachable
// directly, through a relay, or only on a connection it opened itself.
package peer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// Peer is one remote node.
type Peer struct {
	ID     identity.NodeID
	Record storePeer
	// Via is the relay used when no direct connection works.
	Via string
	// Links returns live connections to this peer, any of which may be used.
	Links func(identity.NodeID) []transport.Link
	// Dial opens a new connection when none of the existing ones works.
	Dial func(context.Context) (transport.Link, error)

	mu        sync.Mutex
	preferred transport.Link
}

// storePeer is the subset of store.Peer this package needs, kept minimal so
// tests do not have to build a database row.
type storePeer struct {
	NodeID   identity.NodeID
	LastAddr string
}

// New builds a Peer.
func New(id identity.NodeID, via string, links func(identity.NodeID) []transport.Link, dial func(context.Context) (transport.Link, error)) *Peer {
	return &Peer{ID: id, Via: via, Links: links, Dial: dial}
}

// order returns the links to try: the one that last worked first, then the
// rest. A preference that is no longer present is simply skipped.
func (p *Peer) order() []transport.Link {
	p.mu.Lock()
	pref := p.preferred
	p.mu.Unlock()

	var all []transport.Link
	if p.Links != nil {
		all = p.Links(p.ID)
	}
	if pref == nil {
		return all
	}
	out := make([]transport.Link, 0, len(all))
	out = append(out, pref)
	for _, link := range all {
		if link != pref {
			out = append(out, link)
		}
	}
	return out
}

// Call runs one request over a usable link, trying each in turn.
//
// Only failures that happen before the request is written are retried on
// another link. Once it is written, a failure means the request may have been
// executed, and retrying would run it twice -- an upgrade is not idempotent
// just because it is retried.
func (p *Peer) Call(ctx context.Context, opener func() *raav1.StreamOpen, handle func(transport.Stream) error) error {
	var lastErr error
	for _, link := range p.order() {
		stream, err := link.OpenStream(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if err := wire.WriteFrame(stream, opener()); err != nil {
			stream.Close()
			lastErr = err
			continue
		}
		err = p.finish(stream, handle)
		if err != nil {
			return err
		}
		p.setPreferred(link)
		return nil
	}
	if p.Dial == nil {
		if lastErr == nil {
			lastErr = errors.New("peer: no usable link")
		}
		return lastErr
	}
	link, err := p.Dial(ctx)
	if err != nil {
		if lastErr != nil {
			return fmt.Errorf("%v; %w", lastErr, err)
		}
		return err
	}
	defer link.Close()
	stream, err := link.OpenStream(ctx)
	if err != nil {
		return err
	}
	_ = stream.SetDeadline(time.Now().Add(30 * time.Second))
	if err := wire.WriteFrame(stream, opener()); err != nil {
		stream.Close()
		return err
	}
	return p.finish(stream, handle)
}

func (p *Peer) setPreferred(link transport.Link) {
	p.mu.Lock()
	p.preferred = link
	p.mu.Unlock()
}

func (p *Peer) finish(stream transport.Stream, handle func(transport.Stream) error) error {
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(30 * time.Second))
	return handle(stream)
}

// Info asks the peer what it runs.
func (p *Peer) Info(ctx context.Context) (*raav1.InfoReply, error) {
	var reply raav1.InfoReply
	err := p.Call(ctx,
		func() *raav1.StreamOpen {
			return &raav1.StreamOpen{Kind: &raav1.StreamOpen_Info{Info: &raav1.InfoRequest{}}}
		},
		func(stream transport.Stream) error { return wire.ReadFrame(stream, &reply) },
	)
	if err != nil {
		return nil, err
	}
	return &reply, nil
}

// Upgrade pushes an artifact and returns what the peer says it did.
func (p *Peer) Upgrade(ctx context.Context, payload []byte, version string) (string, error) {
	sum := sha256Hex(payload)
	var reply raav1.ManageReply
	err := p.Call(ctx,
		func() *raav1.StreamOpen {
			return &raav1.StreamOpen{Kind: &raav1.StreamOpen_Manage{Manage: &raav1.ManageRequest{
				Op: "upgrade", Version: version, Sha256: sum, Size: int64(len(payload)),
			}}}
		},
		func(stream transport.Stream) error {
			// A binary is pushed in chunks over whatever path exists.
			// Call's fixed thirty seconds is enough for a message, not for
			// megabytes on a flaky link; allow roughly 256 KiB/s plus setup.
			budget := 60*time.Second + time.Duration(len(payload)/(256<<10))*time.Second
			_ = stream.SetDeadline(time.Now().Add(budget))
			const chunk = 32 << 10
			for off := 0; off < len(payload); off += chunk {
				end := off + chunk
				if end > len(payload) {
					end = len(payload)
				}
				if err := wire.WriteFrame(stream, &raav1.ManageChunk{Data: payload[off:end], Last: end == len(payload)}); err != nil {
					return err
				}
			}
			if err := wire.ReadFrame(stream, &reply); err != nil {
				return err
			}
			if !reply.GetOk() {
				return errors.New(reply.GetError())
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	return reply.GetDetail(), nil
}
