package pairing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// streamTimeout bounds a pairing session. It is generous because the exchange
// stops and waits for two humans to compare a code.
const streamTimeout = 10 * time.Minute

// ErrDeclined is returned when either side declines, or the codes differ.
var ErrDeclined = errors.New("pairing: declined")

// Config is the local side of a pairing session.
type Config struct {
	ID    *identity.Identity
	Store *store.Store

	// Confirm asks a human whether the SAS on screen matches the other side.
	// Returning false aborts the pairing. It must be set.
	Confirm func(sas string) (bool, error)

	// Now is injected for tests; nil means time.Now.
	Now func() time.Time
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Result describes a completed pairing.
type Result struct {
	Peer store.Peer
	SAS  string
}

// Accept waits for one joiner on srv and completes the pairing described by
// inv.
//
// The invite must have been minted by this node: a pairing where the advertised
// identity is not ours would let a peer bind to a node id we cannot sign for.
func Accept(ctx context.Context, cfg Config, srv *transport.Server, inv *Invite) (Result, error) {
	if err := checkConfig(cfg); err != nil {
		return Result{}, err
	}
	if inv.NodeID != cfg.ID.ID || !bytes.Equal(inv.PublicKey, cfg.ID.Public) {
		return Result{}, fmt.Errorf("pairing: the invite was not minted by this node")
	}
	if inv.Expired(cfg.now()) {
		return Result{}, fmt.Errorf("pairing: the invite expired at %s", inv.ExpiresAt.Format(time.RFC3339))
	}

	conn, err := srv.Accept(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("pairing: accept: %w", err)
	}
	defer conn.Close()

	joiner := conn.Peer
	if joiner.NodeID == cfg.ID.ID {
		return Result{}, fmt.Errorf("pairing: refusing to pair a node with itself")
	}

	stream, err := conn.QUIC().AcceptStream(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("pairing: accept stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(cfg.now().Add(streamTimeout))

	var req raav1.PairRequest
	if err := wire.ReadFrame(stream, &req); err != nil {
		return Result{}, fmt.Errorf("pairing: read request: %w", err)
	}
	if want := openProof(inv.Nonce, joiner.NodeID, joiner.PublicKey); !hmac.Equal(req.GetProof(), want) {
		_ = sendResult(stream, false, "bad invite proof")
		return Result{}, fmt.Errorf("%w: the joiner does not hold the invite", ErrDeclined)
	}

	sas := SAS(inv.Nonce, cfg.ID.ID, cfg.ID.Public, joiner.NodeID, joiner.PublicKey)

	accept := &raav1.PairAccept{
		Proof:     ackProof(inv.Nonce, cfg.ID.ID, cfg.ID.Public, joiner.NodeID, joiner.PublicKey),
		ClusterId: inv.ClusterID,
	}
	if err := wire.WriteFrame(stream, accept); err != nil {
		return Result{}, fmt.Errorf("pairing: write accept: %w", err)
	}

	// Both humans must agree. The inviter's answer is collected here, before
	// reading the joiner's, so neither side can be tricked by ordering.
	ok, err := cfg.Confirm(sas)
	if err != nil {
		return Result{}, err
	}

	var confirm raav1.PairConfirm
	if err := wire.ReadFrame(stream, &confirm); err != nil {
		return Result{}, fmt.Errorf("pairing: read confirmation: %w", err)
	}
	if !ok || !confirm.GetAccept() {
		_ = sendResult(stream, false, "declined")
		awaitAck(stream)
		return Result{}, ErrDeclined
	}

	peer := store.Peer{
		NodeID:    joiner.NodeID,
		PublicKey: joiner.PublicKey,
		ClusterID: inv.ClusterID,
		Relation:  relationFor(inv.Kind),
		LastAddr:  conn.RemoteAddr().String(),
	}
	if err := recordPeer(cfg, peer, "inviter"); err != nil {
		_ = sendResult(stream, false, "storage error")
		return Result{}, err
	}
	if err := sendResult(stream, true, ""); err != nil {
		return Result{}, fmt.Errorf("pairing: write result: %w", err)
	}
	// Wait for the joiner to confirm receipt: closing the connection right
	// after writing can drop the last frame.
	awaitAck(stream)
	return Result{Peer: peer, SAS: sas}, nil
}

// Join parses an invite, connects to the inviter, and completes the pairing.
func Join(ctx context.Context, cfg Config, inviteText string) (Result, error) {
	if err := checkConfig(cfg); err != nil {
		return Result{}, err
	}
	inv, err := ParseInvite(inviteText)
	if err != nil {
		return Result{}, err
	}
	if inv.Expired(cfg.now()) {
		return Result{}, fmt.Errorf("pairing: the invite expired at %s", inv.ExpiresAt.Format(time.RFC3339))
	}
	if inv.NodeID == cfg.ID.ID {
		return Result{}, fmt.Errorf("pairing: that invite belongs to this node")
	}

	conn, addr, err := dialAny(ctx, inv.Addresses, cfg.ID)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()

	// The invite names an identity; the connection must present exactly that
	// one, or the code on screen would be meaningless.
	if conn.Peer.NodeID != inv.NodeID || !bytes.Equal(conn.Peer.PublicKey, inv.PublicKey) {
		return Result{}, fmt.Errorf("pairing: connected to %s, but the invite names %s", conn.Peer.NodeID, inv.NodeID)
	}

	stream, err := conn.QUIC().OpenStreamSync(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("pairing: open stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(cfg.now().Add(streamTimeout))

	req := &raav1.PairRequest{
		Proof: openProof(inv.Nonce, cfg.ID.ID, cfg.ID.Public),
	}
	if err := wire.WriteFrame(stream, req); err != nil {
		return Result{}, fmt.Errorf("pairing: write request: %w", err)
	}

	var accept raav1.PairAccept
	if err := wire.ReadFrame(stream, &accept); err != nil {
		return Result{}, fmt.Errorf("pairing: read accept: %w", err)
	}
	want := ackProof(inv.Nonce, inv.NodeID, inv.PublicKey, cfg.ID.ID, cfg.ID.Public)
	if !hmac.Equal(accept.GetProof(), want) {
		return Result{}, fmt.Errorf("%w: the inviter does not hold the invite", ErrDeclined)
	}

	sas := SAS(inv.Nonce, inv.NodeID, inv.PublicKey, cfg.ID.ID, cfg.ID.Public)
	ok, err := cfg.Confirm(sas)
	if err != nil {
		return Result{}, err
	}
	if err := wire.WriteFrame(stream, &raav1.PairConfirm{Accept: ok}); err != nil {
		return Result{}, fmt.Errorf("pairing: write confirmation: %w", err)
	}

	var result raav1.PairResult
	readErr := wire.ReadFrame(stream, &result)
	// Acknowledge before returning, so the inviter's final frame is not lost
	// when this side closes the connection.
	_ = wire.WriteFrame(stream, &raav1.PairResult{Ok: true})
	if readErr != nil {
		return Result{}, fmt.Errorf("pairing: read result: %w", readErr)
	}
	if !result.GetOk() || !ok {
		return Result{}, fmt.Errorf("%w: %s", ErrDeclined, result.GetReason())
	}

	peer := store.Peer{
		NodeID:    inv.NodeID,
		PublicKey: inv.PublicKey,
		ClusterID: accept.GetClusterId(),
		Relation:  relationFor(inv.Kind),
		LastAddr:  addr,
	}
	if err := recordPeer(cfg, peer, "joiner"); err != nil {
		return Result{}, err
	}
	return Result{Peer: peer, SAS: sas}, nil
}

func checkConfig(cfg Config) error {
	if cfg.ID == nil || cfg.Store == nil {
		return errors.New("pairing: config needs an identity and a store")
	}
	if cfg.Confirm == nil {
		return errors.New("pairing: config needs a Confirm callback")
	}
	return nil
}

func relationFor(kind Kind) store.Relation {
	if kind == KindCluster {
		return store.RelationCluster
	}
	return store.RelationFriend
}

func recordPeer(cfg Config, peer store.Peer, side string) error {
	if err := cfg.Store.UpsertPeer(peer); err != nil {
		return err
	}
	_, err := cfg.Store.AppendAudit(store.AuditEntry{
		Actor:  cfg.ID.ID.Raw(),
		Target: peer.NodeID.Raw(),
		Action: "peer.pair",
		Result: "ok",
		Detail: fmt.Sprintf(`{"side":%q,"relation":%q}`, side, string(peer.Relation)),
	})
	return err
}

func dialAny(ctx context.Context, addrs []string, id *identity.Identity) (*transport.Conn, string, error) {
	var lastErr error
	for _, addr := range addrs {
		conn, err := transport.Dial(ctx, addr, id)
		if err == nil {
			return conn, addr, nil
		}
		lastErr = err
	}
	return nil, "", fmt.Errorf("pairing: no advertised address was reachable: %w", lastErr)
}

func sendResult(stream interface{ Write([]byte) (int, error) }, ok bool, reason string) error {
	return wire.WriteFrame(stream, &raav1.PairResult{Ok: ok, Reason: reason})
}

// awaitAck reads the peer's final frame. Failure is not fatal: the outcome has
// already been decided, this only helps the peer finish cleanly.
func awaitAck(stream interface {
	Read([]byte) (int, error)
	SetDeadline(time.Time) error
}) {
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	var ack raav1.PairResult
	_ = wire.ReadFrame(stream, &ack)
}
