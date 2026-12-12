package pairing

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"errors"
	"fmt"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/peersync"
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

	// Advertise tells the inviter where this node will listen once it serves.
	Advertise []string

	// Transport selects the link type; empty means auto.
	Transport transport.Mode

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
// Acceptor is satisfied by both the QUIC server and the TCP server, so pairing
// works over whichever transport the network allows.
type Acceptor interface {
	Accept(ctx context.Context) (transport.Link, error)
}

func Accept(ctx context.Context, cfg Config, srv Acceptor, inv *Invite) (Result, error) {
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

	joiner := conn.PeerInfo()
	if joiner.NodeID == cfg.ID.ID {
		return Result{}, fmt.Errorf("pairing: refusing to pair a node with itself")
	}

	stream, err := conn.AcceptStream(ctx)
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

	if inv.Kind == KindCluster {
		if err := admitToCluster(cfg, inv.ClusterID, joiner); err != nil {
			_ = sendResult(stream, false, "cluster update failed")
			return Result{}, err
		}
		if err := sendClusterLog(cfg, stream, inv.ClusterID); err != nil {
			return Result{}, err
		}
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

	conn, addr, err := dialAny(ctx, inv.Addresses, cfg.ID, cfg.transportMode())
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()

	// The invite names an identity; the connection must present exactly that
	// one, or the code on screen would be meaningless.
	linkPeer := conn.PeerInfo()
	if linkPeer.NodeID != inv.NodeID || !bytes.Equal(linkPeer.PublicKey, inv.PublicKey) {
		return Result{}, fmt.Errorf("pairing: connected to %s, but the invite names %s", linkPeer.NodeID, inv.NodeID)
	}

	stream, err := conn.OpenStream(ctx)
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

	if inv.Kind == KindCluster {
		if err := receiveClusterLog(cfg, stream); err != nil {
			return Result{}, err
		}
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

// admitToCluster appends the add event that makes joiner a member.
func admitToCluster(cfg Config, clusterID string, joiner transport.Peer) error {
	seq, err := cfg.Store.NextSeq(clusterID)
	if err != nil {
		return err
	}
	ev, err := store.NewAddEvent(cfg.ID, clusterID, seq, joiner.NodeID.Raw(), joiner.PublicKey)
	if err != nil {
		return err
	}
	if err := cfg.Store.AppendClusterEvent(ev); err != nil {
		return err
	}
	_, err = cfg.Store.AppendAudit(store.AuditEntry{
		Actor:  cfg.ID.ID.Raw(),
		Target: joiner.NodeID.Raw(),
		Action: "cluster.member.add",
		Result: "ok",
		Detail: fmt.Sprintf(`{"cluster":%q,"seq":%d}`, clusterID, seq),
	})
	return err
}

// sendClusterLog ships the full membership log so the joiner can verify it
// independently rather than trusting our summary.
func sendClusterLog(cfg Config, w interface{ Write([]byte) (int, error) }, clusterID string) error {
	events, err := cfg.Store.ListClusterEvents(clusterID)
	if err != nil {
		return err
	}
	sync := &raav1.ClusterSync{}
	for _, e := range events {
		sync.Events = append(sync.Events, toProtoEvent(e))
	}
	if err := wire.WriteFrame(w, sync); err != nil {
		return fmt.Errorf("pairing: send cluster log: %w", err)
	}
	return nil
}

// receiveClusterLog verifies and adopts the inviter's cluster.
func receiveClusterLog(cfg Config, r interface{ Read([]byte) (int, error) }) error {
	var sync raav1.ClusterSync
	if err := wire.ReadFrame(r, &sync); err != nil {
		return fmt.Errorf("pairing: read cluster log: %w", err)
	}
	events := make([]store.ClusterEvent, 0, len(sync.GetEvents()))
	for _, e := range sync.GetEvents() {
		events = append(events, fromProtoEvent(e))
	}
	members, err := cluster.Verify(events)
	if err != nil {
		return fmt.Errorf("pairing: %w", err)
	}
	if !members.IsMember(cfg.ID.ID.Raw()) {
		return fmt.Errorf("pairing: the cluster log does not include this node")
	}
	if err := cfg.Store.InsertClusterEvents(events); err != nil {
		return err
	}
	if err := cfg.Store.SetState(store.StateClusterID, events[0].ClusterID); err != nil {
		return err
	}
	// Record every member, not just the inviter: without the full set this
	// node cannot pre-establish relay links to the members it has never
	// connected to, and would be unreachable to them.
	return peersync.RecordMembers(cfg.Store, events[0].ClusterID, members, cfg.ID.ID)
}

func toProtoEvent(e store.ClusterEvent) *raav1.ClusterEvent {
	return &raav1.ClusterEvent{
		ClusterId:  e.ClusterID,
		Seq:        e.Seq,
		Type:       string(e.Type),
		SubjectId:  e.SubjectID,
		SubjectKey: e.SubjectKey,
		ById:       e.ByID,
		ByKey:      e.ByKey,
		Sig:        e.Sig,
		Ts:         e.TS,
	}
}

func fromProtoEvent(e *raav1.ClusterEvent) store.ClusterEvent {
	return store.ClusterEvent{
		ClusterID:  e.GetClusterId(),
		Seq:        e.GetSeq(),
		Type:       store.EventType(e.GetType()),
		SubjectID:  e.GetSubjectId(),
		SubjectKey: ed25519.PublicKey(e.GetSubjectKey()),
		ByID:       e.GetById(),
		ByKey:      ed25519.PublicKey(e.GetByKey()),
		Sig:        e.GetSig(),
		TS:         e.GetTs(),
	}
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

func dialAny(ctx context.Context, addrs []string, id *identity.Identity, mode transport.Mode) (transport.Link, string, error) {
	var lastErr error
	for _, addr := range addrs {
		conn, err := transport.DialMode(ctx, addr, id, mode)
		if err == nil {
			return conn, addr, nil
		}
		lastErr = err
	}
	return nil, "", fmt.Errorf("pairing: no advertised address was reachable: %w", lastErr)
}

// transportMode returns the configured mode, defaulting to auto so a UDP-blocked
// network falls back to TCP without the user having to know.
func (c Config) transportMode() transport.Mode {
	if c.Transport == "" {
		return transport.ModeAuto
	}
	return c.Transport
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

// JoinVia pairs with a daemon that serves pairing on its main listener.
//
// The confirmation happens on the inviter's side: this side displays the code
// and waits. Nothing is confirmed here, and the code never travels.
func JoinVia(ctx context.Context, cfg Config, inviteText string, onSAS func(string)) (Result, error) {
	if cfg.ID == nil || cfg.Store == nil {
		return Result{}, errors.New("pairing: config needs an identity and a store")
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

	link, addr, err := dialAny(ctx, inv.Addresses, cfg.ID, cfg.transportMode())
	if err != nil {
		return Result{}, err
	}
	defer link.Close()

	peer := link.PeerInfo()
	if peer.NodeID != inv.NodeID || !bytes.Equal(peer.PublicKey, inv.PublicKey) {
		return Result{}, fmt.Errorf("pairing: connected to %s, but the invite names %s", peer.NodeID, inv.NodeID)
	}

	stream, err := link.OpenStream(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("pairing: open stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(cfg.now().Add(streamTimeout))

	req := &raav1.PairRequest{
		InviteId:  inv.ID,
		Proof:     openProof(inv.Nonce, cfg.ID.ID, cfg.ID.Public),
		Addresses: cfg.Advertise,
	}
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Pair{Pair: req},
	}); err != nil {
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
	if onSAS != nil {
		onSAS(sas)
	}

	var sync raav1.ClusterSync
	if err := wire.ReadFrame(stream, &sync); err != nil {
		return Result{}, fmt.Errorf("pairing: read cluster log: %w", err)
	}
	var result raav1.PairResult
	if err := wire.ReadFrame(stream, &result); err != nil {
		return Result{}, fmt.Errorf("pairing: read result: %w", err)
	}
	if !result.GetOk() {
		return Result{}, fmt.Errorf("%w: %s", ErrDeclined, result.GetReason())
	}

	peerRecord := store.Peer{
		NodeID:    inv.NodeID,
		PublicKey: inv.PublicKey,
		ClusterID: accept.GetClusterId(),
		Relation:  relationFor(inv.Kind),
		LastAddr:  addr,
	}
	if err := recordPeer(cfg, peerRecord, "joiner"); err != nil {
		return Result{}, err
	}

	if inv.Kind == KindCluster {
		events := fromProtoEvents(sync.GetEvents())
		if len(events) > 0 {
			members, err := cluster.Verify(events)
			if err != nil {
				return Result{}, fmt.Errorf("pairing: %w", err)
			}
			if err := cfg.Store.InsertClusterEvents(events); err != nil {
				return Result{}, err
			}
			if err := cfg.Store.SetState(store.StateClusterID, events[0].ClusterID); err != nil {
				return Result{}, err
			}
			if err := peersync.RecordMembers(cfg.Store, events[0].ClusterID, members, cfg.ID.ID); err != nil {
				return Result{}, err
			}
		}
	}
	return Result{Peer: peerRecord, SAS: sas}, nil
}

func fromProtoEvents(in []*raav1.ClusterEvent) []store.ClusterEvent {
	out := make([]store.ClusterEvent, 0, len(in))
	for _, e := range in {
		out = append(out, fromProtoEvent(e))
	}
	return out
}
