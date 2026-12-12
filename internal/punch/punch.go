// Package punch establishes a direct connection between two nodes that are
// both behind NAT, without a relay.
//
// The trick is timing: both sides ask a publicly reachable node what address it
// sees for the other, then dial that address at the same moment. Each NAT
// already has an outbound mapping, so the peer's packets match it instead of
// being dropped as unsolicited.
//
// It only works for NATs that use endpoint-independent mapping. Symmetric NAT
// produces a different mapping per destination and will fail; that is what the
// relay fallback is for.
package punch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// Config describes one side of a punch attempt.
type Config struct {
	ID           *identity.Identity
	SignalerAddr string
	Target       identity.NodeID
	// ListenAddr is the local UDP address. Use the port that is reachable, if
	// any; an ephemeral port also works when both sides can punch.
	ListenAddr string
	// Timeout bounds the whole attempt.
	Timeout time.Duration
}

// Result is a live link to the peer.
type Result struct {
	Link      transport.Link
	PeerAddr  string
	LocalAddr string
}

// Run asks the signaler for the peer's address and races a dial against an
// inbound connection.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "0.0.0.0:0"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	// One endpoint for both roles: the address the signaler observes and the
	// address we punch from must be the same socket, or the NAT mapping we
	// learn about is not the one the peer's packets will hit.
	ep, err := transport.NewEndpoint(cfg.ListenAddr, cfg.ID)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			ep.Close()
		}
	}()

	srv, err := ep.Listen()
	if err != nil {
		return nil, err
	}

	inbound := make(chan transport.Link, 4)
	go func() {
		for {
			link, err := srv.Accept(ctx)
			if err != nil {
				return
			}
			select {
			case inbound <- link:
			case <-ctx.Done():
				link.Close()
				return
			}
		}
	}()

	peerAddr, err := lookup(ctx, ep, cfg)
	if err != nil {
		srv.Close()
		return nil, err
	}

	if os.Getenv("RAA_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "punch: local=%s peer=%s\n", ep.Addr(), peerAddr)
	}

	// Now both sides know each other; dial immediately and in parallel with
	// accepting the peer's simultaneous attempt.
	outbound := make(chan transport.Link, 1)
	go func() {
		link, err := ep.Dial(ctx, peerAddr, cfg.ID)
		if err == nil {
			select {
			case outbound <- link:
			case <-ctx.Done():
				link.Close()
			}
		}
	}()

	for {
		select {
		case link := <-outbound:
			if link.PeerInfo().NodeID != cfg.Target {
				link.Close()
				continue
			}
			srv.Close()
			ok = true
			return &Result{
				Link:      &ownedLink{Link: link, ep: ep},
				PeerAddr:  peerAddr,
				LocalAddr: ep.Addr().String(),
			}, nil

		case link := <-inbound:
			if link.PeerInfo().NodeID != cfg.Target {
				link.Close()
				continue
			}
			srv.Close()
			ok = true
			return &Result{
				Link:      &ownedLink{Link: link, ep: ep},
				PeerAddr:  peerAddr,
				LocalAddr: ep.Addr().String(),
			}, nil

		case <-ctx.Done():
			srv.Close()
			return nil, fmt.Errorf("punch: no direct connection to %s: %w", cfg.Target, ctx.Err())
		}
	}
}

// lookup registers with the signaler and waits for the peer's observed address.
func lookup(ctx context.Context, ep *transport.Endpoint, cfg Config) (string, error) {
	link, err := ep.Dial(ctx, cfg.SignalerAddr, cfg.ID)
	if err != nil {
		return "", fmt.Errorf("punch: reach signaler: %w", err)
	}
	defer link.Close()

	stream, err := link.OpenStream(ctx)
	if err != nil {
		return "", fmt.Errorf("punch: open signal stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(cfg.Timeout))

	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Punch{Punch: &raav1.PunchRegister{TargetId: cfg.Target.Raw()}},
	}); err != nil {
		return "", fmt.Errorf("punch: register: %w", err)
	}
	var peer raav1.PunchPeer
	if err := wire.ReadFrame(stream, &peer); err != nil {
		return "", fmt.Errorf("punch: read peer address: %w", err)
	}
	if peer.GetAddress() == "" {
		return "", errors.New("punch: the signaler never saw the peer")
	}
	return peer.GetAddress(), nil
}

// ownedLink keeps the endpoint alive for as long as the link.
type ownedLink struct {
	transport.Link
	ep *transport.Endpoint
}

func (l *ownedLink) Close() error {
	err := l.Link.Close()
	if l.ep != nil {
		err = errors.Join(err, l.ep.Close())
		l.ep = nil
	}
	return err
}

// Echo proves the punched path carries data in both directions.
//
// Both sides run it, so each answers the other's probe.
func Echo(ctx context.Context, link transport.Link, payload []byte) error {
	serveErr := make(chan error, 1)
	go func() {
		s, err := link.AcceptStream(ctx)
		if err != nil {
			serveErr <- err
			return
		}
		defer s.Close()
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(s, buf); err != nil {
			serveErr <- err
			return
		}
		_, err = s.Write(buf)
		serveErr <- err
	}()

	s, err := link.OpenStream(ctx)
	if err != nil {
		return fmt.Errorf("punch: open echo stream: %w", err)
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := s.Write(payload); err != nil {
		return fmt.Errorf("punch: echo write: %w", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(s, buf); err != nil {
		return fmt.Errorf("punch: echo read: %w", err)
	}
	if string(buf) != string(payload) {
		return fmt.Errorf("punch: echo mismatch")
	}
	return <-serveErr
}
