// Package identity implements node identity: an Ed25519 key pair, the derived
// node_id, and at-rest storage of the private key.
//
// The private key is the single most sensitive artifact in the system: it
// authenticates the node to every peer and signs cluster membership events.
// Nothing in this package may serialize it to JSON, log it, or expose it over
// any interface.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
)

const (
	// nodeIDBytes is how much of the public-key digest becomes the identifier.
	// 10 bytes = 80 bits, rendered as 16 base32 characters.
	nodeIDBytes = 10
	// NodeIDLen is the rendered length of a NodeID.
	NodeIDLen = 16
)

// crockford is Crockford base32: it omits I, L, O and U so that identifiers
// survive being read aloud or copied by hand.
var crockford = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// NodeID is a short, stable, globally unique identifier derived from a public
// key. It is never accepted on its own: any peer claiming an ID must also
// present the public key, and the ID is recomputed from it.
type NodeID string

// DeriveNodeID returns the identifier for a public key.
//
// The mapping is one-way: an ID cannot be turned back into a key, so every
// message that needs the key carries it explicitly and has it checked here.
func DeriveNodeID(pub ed25519.PublicKey) NodeID {
	sum := sha256.Sum256(pub)
	enc := crockford.EncodeToString(sum[:nodeIDBytes])
	return NodeID(enc[:NodeIDLen])
}

// DeriveClusterID returns the cluster identifier founded by pub.
//
// It is domain-separated from NodeID on purpose: a cluster identity should not
// be mistakable for the founding node's identity, even though both are derived
// from the same key.
func DeriveClusterID(pub ed25519.PublicKey) string {
	h := sha256.New()
	h.Write([]byte("raa/v1/cluster"))
	h.Write(pub)
	sum := h.Sum(nil)
	return crockford.EncodeToString(sum[:nodeIDBytes])
}

// String renders the ID in 4-4-4-4 groups, which is how humans compare it.
func (n NodeID) String() string {
	s := string(n)
	if len(s) != NodeIDLen {
		return s
	}
	return fmt.Sprintf("%s-%s-%s-%s", s[0:4], s[4:8], s[8:12], s[12:16])
}

// Raw returns the ungrouped form, for filenames and wire encoding.
func (n NodeID) Raw() string { return string(n) }

// ParseNodeID accepts the display form, the raw form, and common transcription
// mistakes (lower case, hyphens, spaces, I/L for 1, O for 0).
func ParseNodeID(s string) (NodeID, error) {
	var b []rune
	for _, r := range s {
		switch r {
		case '-', ' ', '\t', '\n':
			continue
		case 'i', 'I', 'l', 'L':
			r = '1'
		case 'o', 'O':
			r = '0'
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		b = append(b, r)
	}
	if len(b) != NodeIDLen {
		return "", fmt.Errorf("identity: node_id must be %d characters, got %d", NodeIDLen, len(b))
	}
	for _, r := range b {
		if _, ok := decodeCrockford(r); !ok {
			return "", fmt.Errorf("identity: node_id contains invalid character %q", r)
		}
	}
	return NodeID(string(b)), nil
}

func decodeCrockford(r rune) (byte, bool) {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	for i := 0; i < len(alphabet); i++ {
		if rune(alphabet[i]) == r {
			return byte(i), true
		}
	}
	return 0, false
}

// EncodeBase32 renders bytes in the same alphabet as node ids, so that
// anything a human has to transcribe looks and behaves consistently.
func EncodeBase32(b []byte) string {
	return crockford.EncodeToString(b)
}

// DecodeBase32 reverses EncodeBase32, tolerating separators, lower case and
// the usual confusables.
func DecodeBase32(s string) ([]byte, error) {
	var b []rune
	for _, r := range s {
		switch r {
		case '-', ' ', '\t', '\n', '\r':
			continue
		case 'i', 'I', 'l', 'L':
			r = '1'
		case 'o', 'O':
			r = '0'
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		b = append(b, r)
	}
	out, err := crockford.DecodeString(string(b))
	if err != nil {
		return nil, fmt.Errorf("identity: decode base32: %w", err)
	}
	return out, nil
}

// Identity is a node's long-term key pair and derived ID.
type Identity struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	ID      NodeID
}

// Generate creates a fresh identity from the system CSPRNG.
func Generate() (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: generate key: %w", err)
	}
	return &Identity{Private: priv, Public: pub, ID: DeriveNodeID(pub)}, nil
}

// FromPrivate rebuilds an identity from a stored private key.
func FromPrivate(priv ed25519.PrivateKey) (*Identity, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("identity: malformed private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("identity: private key has no public half")
	}
	return &Identity{Private: priv, Public: pub, ID: DeriveNodeID(pub)}, nil
}

// Sign signs msg. The signature algorithm never appears on the wire, so
// callers must not prepend one either: peers verify by trying the suites they
// support (see docs/design.zh-CN.md §6.7).
func (i *Identity) Sign(msg []byte) []byte {
	return ed25519.Sign(i.Private, msg)
}

// Verify reports whether sig is a valid signature of msg under pub.
func Verify(pub ed25519.PublicKey, msg, sig []byte) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}

// Matches reports whether the given public key derives this identity's ID.
func (i *Identity) Matches(pub ed25519.PublicKey) bool {
	return DeriveNodeID(pub) == i.ID
}
