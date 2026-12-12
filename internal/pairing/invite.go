// Package pairing establishes mutual trust between two nodes.
//
// The design has no account server: two strangers prove to each other that
// they hold the same one-shot secret (the invite nonce), then a human compares
// a short code on both screens. Only if both checks pass do the nodes record
// each other as peers.
package pairing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
)

const (
	// InviteVersion is bumped when the invite format changes incompatibly.
	InviteVersion uint32 = 1
	// nonceSize is the size of the invite secret, in bytes.
	nonceSize = 32
	// defaultTTL is how long an invite stays usable.
	defaultTTL = 30 * time.Minute
)

// Kind is the relationship an invite asks for.
type Kind string

const (
	// KindFriend creates a cross-cluster friendship: per-resource grants only.
	KindFriend Kind = "friend"
	// KindCluster adds the joiner to the inviter's cluster: full sharing,
	// including administrative authority.
	KindCluster Kind = "cluster"
)

// Invite is a one-shot pairing token.
//
// Treat it as a secret: it contains the nonce, and anyone who has it can
// attempt a pairing. That is also why it expires and is single use.
type Invite struct {
	// ID names this invite inside the daemon that minted it.
	ID        string
	NodeID    identity.NodeID
	PublicKey ed25519.PublicKey
	Addresses []string
	Nonce     []byte
	ExpiresAt time.Time
	ClusterID string
	Kind      Kind
}

// NewInvite mints an invite for id.
//
// now is injected rather than read from the clock so tests can move time.
func NewInvite(id *identity.Identity, addrs []string, kind Kind, clusterID string, ttl time.Duration, now time.Time) (*Invite, error) {
	if len(addrs) == 0 {
		return nil, fmt.Errorf("pairing: an invite needs at least one address")
	}
	if kind != KindFriend && kind != KindCluster {
		return nil, fmt.Errorf("pairing: unknown invite kind %q", kind)
	}
	if kind == KindCluster && clusterID == "" {
		return nil, fmt.Errorf("pairing: a cluster invite needs a cluster id")
	}
	if ttl <= 0 {
		ttl = defaultTTL
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("pairing: generate nonce: %w", err)
	}
	inviteID := make([]byte, 8)
	if _, err := rand.Read(inviteID); err != nil {
		return nil, fmt.Errorf("pairing: generate invite id: %w", err)
	}
	return &Invite{
		ID:        identity.EncodeBase32(inviteID),
		NodeID:    id.ID,
		PublicKey: id.Public,
		Addresses: append([]string(nil), addrs...),
		Nonce:     nonce,
		ExpiresAt: now.Add(ttl).UTC().Truncate(time.Second),
		ClusterID: clusterID,
		Kind:      kind,
	}, nil
}

// Expired reports whether the invite is past its deadline.
func (i *Invite) Expired(now time.Time) bool {
	return !now.Before(i.ExpiresAt)
}

// String renders the invite as grouped base32 that survives copy-paste and
// being read aloud.
func (i *Invite) String() (string, error) {
	raw, err := proto.Marshal(i.toProto())
	if err != nil {
		return "", fmt.Errorf("pairing: encode invite: %w", err)
	}
	raw = append(raw, checksum(raw)...)
	enc := identity.EncodeBase32(raw)
	var b strings.Builder
	for n, r := range enc {
		if n > 0 && n%8 == 0 {
			b.WriteByte('-')
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

func (i *Invite) toProto() *raav1.Invite {
	return &raav1.Invite{
		Id:        i.ID,
		Version:   InviteVersion,
		NodeId:    i.NodeID.Raw(),
		PublicKey: i.PublicKey,
		Addresses: i.Addresses,
		Nonce:     i.Nonce,
		ExpiresAt: i.ExpiresAt.Unix(),
		ClusterId: i.ClusterID,
		Kind:      string(i.Kind),
	}
}

// ParseInvite decodes and validates an invite string.
//
// Expiry is deliberately not checked here: whether an invite is still usable
// is a decision for the caller, and a parse function that silently rejects
// "expired" makes it hard to distinguish a typo from a stale code.
func ParseInvite(s string) (*Invite, error) {
	raw, err := identity.DecodeBase32(s)
	if err != nil {
		return nil, fmt.Errorf("pairing: invite is not valid base32: %w", err)
	}
	if len(raw) <= checksumLen {
		return nil, fmt.Errorf("pairing: invite is too short")
	}
	payload, want := raw[:len(raw)-checksumLen], raw[len(raw)-checksumLen:]
	if got := checksum(payload); !bytes.Equal(got, want) {
		return nil, fmt.Errorf("pairing: invite checksum mismatch (a typo?)")
	}
	raw = payload
	var msg raav1.Invite
	if err := proto.Unmarshal(raw, &msg); err != nil {
		return nil, fmt.Errorf("pairing: invite is malformed: %w", err)
	}
	if msg.GetVersion() != InviteVersion {
		return nil, fmt.Errorf("pairing: unsupported invite version %d", msg.GetVersion())
	}
	if len(msg.GetPublicKey()) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("pairing: invite public key is malformed")
	}
	pub := ed25519.PublicKey(msg.GetPublicKey())
	id, err := identity.ParseNodeID(msg.GetNodeId())
	if err != nil {
		return nil, fmt.Errorf("pairing: invite node id is malformed")
	}
	if derived := identity.DeriveNodeID(pub); derived != id {
		return nil, fmt.Errorf("pairing: invite node id does not match its key")
	}
	if len(msg.GetNonce()) != nonceSize {
		return nil, fmt.Errorf("pairing: invite nonce is malformed")
	}
	if len(msg.GetAddresses()) == 0 {
		return nil, fmt.Errorf("pairing: invite has no addresses")
	}
	kind := Kind(msg.GetKind())
	if kind != KindFriend && kind != KindCluster {
		return nil, fmt.Errorf("pairing: invite has unknown kind %q", msg.GetKind())
	}
	if msg.GetId() == "" {
		return nil, fmt.Errorf("pairing: invite has no id")
	}
	return &Invite{
		ID:        msg.GetId(),
		NodeID:    id,
		PublicKey: pub,
		Addresses: append([]string(nil), msg.GetAddresses()...),
		Nonce:     append([]byte(nil), msg.GetNonce()...),
		ExpiresAt: time.Unix(msg.GetExpiresAt(), 0).UTC(),
		ClusterID: msg.GetClusterId(),
		Kind:      kind,
	}, nil
}

// writeField appends a length-prefixed field, so concatenations can never be
// reinterpreted as different data.
// checksumLen is the number of trailing bytes that make a mistyped invite fail
// loudly instead of decoding into a different, still-valid message.
const checksumLen = 4

func checksum(payload []byte) []byte {
	h := sha256.New()
	h.Write([]byte("raa/v1/invite"))
	h.Write(payload)
	return h.Sum(nil)[:checksumLen]
}

func writeField(dst *strings.Builder, b []byte) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	dst.Write(n[:])
	dst.Write(b)
}
