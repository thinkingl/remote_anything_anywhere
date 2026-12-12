package pairing

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/cluster"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/peersync"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// DefaultConfirmTimeout bounds how long a pairing waits for its operator.
const DefaultConfirmTimeout = 5 * time.Minute

// Pending is one pairing that is waiting for a human decision.
type Pending struct {
	ID        string
	Peer      identity.NodeID
	PublicKey ed25519.PublicKey
	SAS       string
	Kind      Kind
	Expires   time.Time

	attempts int
	decision chan bool
	once     sync.Once
}

func (p *Pending) resolve(ok bool) {
	p.once.Do(func() { p.decision <- ok })
}

// PendingView is the JSON-facing description of a pending pairing.
type PendingView struct {
	ID      string    `json:"id"`
	PeerID  string    `json:"peer_id"`
	Kind    string    `json:"kind"`
	SAS     string    `json:"sas"`
	Expires time.Time `json:"expires_at"`
}

// Manager owns pairing state inside a running node.
//
// Pairing happens on the daemon's existing listener as one more stream type,
// so adding a node never requires stopping the service or opening a port.
type Manager struct {
	ID      *identity.Identity
	Store   *store.Store
	Cluster string

	// ConfirmTimeout is how long a pending pairing survives without an answer.
	ConfirmTimeout time.Duration

	mu      sync.Mutex
	invites map[string]*Invite
	pending map[string]*Pending
}

// NewManager returns a manager with no pending state.
func NewManager(id *identity.Identity, st *store.Store, clusterID string) *Manager {
	return &Manager{
		ID:             id,
		Store:          st,
		Cluster:        clusterID,
		ConfirmTimeout: DefaultConfirmTimeout,
		invites:        map[string]*Invite{},
		pending:        map[string]*Pending{},
	}
}

// CreateInvite mints an invite and remembers it.
func (m *Manager) CreateInvite(addrs []string, kind Kind, ttl time.Duration) (*Invite, error) {
	inv, err := NewInvite(m.ID, addrs, kind, m.Cluster, ttl, time.Now())
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.invites[inv.ID] = inv
	m.mu.Unlock()
	return inv, nil
}

// ListPending returns the pairings waiting for a decision.
func (m *Manager) ListPending() []PendingView {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PendingView, 0, len(m.pending))
	for _, p := range m.pending {
		out = append(out, PendingView{
			ID:      p.ID,
			PeerID:  p.Peer.Raw(),
			Kind:    string(p.Kind),
			SAS:     p.SAS,
			Expires: p.Expires,
		})
	}
	return out
}

// Confirm accepts a pending pairing only if the typed code matches the code
// this node derived. The comparison is the security check, not a formality:
// an operator who cannot see the right code cannot authorize a pairing.
func (m *Manager) Confirm(id, typed string) error {
	m.mu.Lock()
	p, ok := m.pending[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("pairing: no such pending pairing")
	}

	if normalizeCode(typed) != normalizeCode(p.SAS) {
		// A typo should not destroy the pairing, but attempts are bounded:
		// unlimited retries turn the code into a guessable secret.
		m.mu.Lock()
		p.attempts++
		tooMany := p.attempts >= maxConfirmAttempts
		if tooMany {
			delete(m.pending, id)
		}
		m.mu.Unlock()

		_, _ = m.Store.AppendAudit(store.AuditEntry{
			Actor: m.ID.ID.Raw(), Target: p.Peer.Raw(),
			Action: "pair.confirm", Result: "denied",
			Detail: fmt.Sprintf(`{"reason":"code mismatch","attempt":%d}`, p.attempts),
		})
		if tooMany {
			p.resolve(false)
			return fmt.Errorf("pairing: too many wrong attempts, pairing rejected")
		}
		return fmt.Errorf("pairing: confirmation code does not match (%d/%d)", p.attempts, maxConfirmAttempts)
	}

	m.mu.Lock()
	delete(m.pending, id)
	m.mu.Unlock()
	p.resolve(true)
	return nil
}

// maxConfirmAttempts bounds how many times an operator can mistype a code.
const maxConfirmAttempts = 3

// Reject refuses a pending pairing.
func (m *Manager) Reject(id string) error {
	m.mu.Lock()
	p, ok := m.pending[id]
	if ok {
		delete(m.pending, id)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("pairing: no such pending pairing")
	}
	p.resolve(false)
	return nil
}

// Handle runs the server side of a pairing handshake on an open stream.
func (m *Manager) Handle(ctx context.Context, link transport.Link, stream transport.Stream, req *raav1.PairRequest) {
	// Every reply after the handshake is: PairAccept, ClusterSync, PairResult.
	// Keeping the shape fixed means the joiner never has to guess which
	// message came next on a failed attempt.
	fail := func(reason string) {
		_ = wire.WriteFrame(stream, &raav1.PairAccept{})
		_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
		_ = wire.WriteFrame(stream, &raav1.PairResult{Ok: false, Reason: reason})
	}
	finish := func(ok bool, reason string) {
		_ = wire.WriteFrame(stream, &raav1.PairResult{Ok: ok, Reason: reason})
	}

	inv, err := m.takeInvite(req.GetInviteId())
	if err != nil {
		fail("invalid or expired invite")
		return
	}

	peer := link.PeerInfo()
	if peer.NodeID == m.ID.ID {
		fail("cannot pair with self")
		return
	}
	if !hmac.Equal(req.GetProof(), openProof(inv.Nonce, peer.NodeID, peer.PublicKey)) {
		_, _ = m.Store.AppendAudit(store.AuditEntry{
			Actor: m.ID.ID.Raw(), Target: peer.NodeID.Raw(),
			Action: "pair.open", Result: "denied",
			Detail: `{"reason":"invite proof mismatch"}`,
		})
		fail("invite proof mismatch")
		return
	}

	sas := SAS(inv.Nonce, m.ID.ID, m.ID.Public, peer.NodeID, peer.PublicKey)
	pairingID := randomID()
	p := &Pending{
		ID:        pairingID,
		Peer:      peer.NodeID,
		PublicKey: peer.PublicKey,
		SAS:       sas,
		Kind:      inv.Kind,
		Expires:   time.Now().Add(m.ConfirmTimeout),
		decision:  make(chan bool, 1),
	}
	m.mu.Lock()
	m.pending[pairingID] = p
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, pairingID)
		m.mu.Unlock()
	}()

	accept := &raav1.PairAccept{
		Proof:     ackProof(inv.Nonce, m.ID.ID, m.ID.Public, peer.NodeID, peer.PublicKey),
		ClusterId: m.Cluster,
		PairingId: pairingID,
	}
	if err := wire.WriteFrame(stream, accept); err != nil {
		return
	}

	select {
	case ok := <-p.decision:
		if !ok {
			_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
			finish(false, "declined")
			return
		}
	case <-time.After(m.ConfirmTimeout):
		_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
		finish(false, "confirmation timed out")
		return
	case <-ctx.Done():
		return
	}

	if err := m.commit(inv, peer, req.GetAddresses()); err != nil {
		_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
		finish(false, "storage error")
		return
	}
	if inv.Kind == KindCluster {
		if err := m.AddMember(peer.NodeID, peer.PublicKey); err != nil {
			_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
			finish(false, "cluster update failed")
			return
		}
		if err := m.SendClusterLog(stream); err != nil {
			return
		}
	} else {
		_ = wire.WriteFrame(stream, &raav1.ClusterSync{})
	}
	finish(true, "")
}

func (m *Manager) takeInvite(id string) (*Invite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inv, ok := m.invites[id]
	if !ok {
		return nil, fmt.Errorf("pairing: unknown invite")
	}
	delete(m.invites, id)
	if inv.Expired(time.Now()) {
		return nil, fmt.Errorf("pairing: invite expired")
	}
	return inv, nil
}

// commit records the peer and, for a cluster invite, the membership event.
func (m *Manager) commit(inv *Invite, peer transport.Peer, advertised []string) error {
	relation := store.RelationFriend
	if inv.Kind == KindCluster {
		relation = store.RelationCluster
	}
	if err := m.Store.UpsertPeer(store.Peer{
		NodeID:    peer.NodeID,
		PublicKey: peer.PublicKey,
		ClusterID: inv.ClusterID,
		Relation:  relation,
		LastAddr:  firstAddr(advertised, peer.Addr.String()),
	}); err != nil {
		return err
	}
	_, _ = m.Store.AppendAudit(store.AuditEntry{
		Actor: m.ID.ID.Raw(), Target: peer.NodeID.Raw(),
		Action: "peer.pair", Result: "ok",
		Detail: fmt.Sprintf(`{"kind":%q}`, string(inv.Kind)),
	})
	return nil
}

// SendClusterLog ships the membership log after a successful cluster pairing.
func (m *Manager) SendClusterLog(stream transport.Stream) error {
	events, err := m.Store.ListClusterEvents(m.Cluster)
	if err != nil {
		return err
	}
	sync := &raav1.ClusterSync{}
	for _, e := range events {
		sync.Events = append(sync.Events, toProtoEvent(e))
	}
	return wire.WriteFrame(stream, sync)
}

// AddMember appends the membership event for a newly paired node.
func (m *Manager) AddMember(peer identity.NodeID, key ed25519.PublicKey) error {
	seq, err := m.Store.NextSeq(m.Cluster)
	if err != nil {
		return err
	}
	ev, err := store.NewAddEvent(m.ID, m.Cluster, seq, peer.Raw(), key)
	if err != nil {
		return err
	}
	if err := m.Store.AppendClusterEvent(ev); err != nil {
		return err
	}
	// Re-verify the log we just extended and mirror its members locally.
	events, err := m.Store.ListClusterEvents(m.Cluster)
	if err != nil {
		return err
	}
	members, err := cluster.Verify(events)
	if err != nil {
		return err
	}
	return peersync.RecordMembers(m.Store, m.Cluster, members, m.ID.ID)
}

// firstAddr prefers what the joiner says it will listen on; the observed
// source address is an ephemeral port and cannot be dialled later.
func firstAddr(advertised []string, fallback string) string {
	for _, a := range advertised {
		if a != "" {
			return a
		}
	}
	return fallback
}

func randomID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return identity.EncodeBase32(buf)
}

// normalizeCode makes comparison tolerant of how the code was typed: lower
// case, missing or extra separators.
func normalizeCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
