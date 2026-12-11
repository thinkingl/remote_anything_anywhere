package pairing

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strings"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// Labels domain-separate every value derived from the same invite nonce, so a
// proof for one purpose can never be replayed as another.
const (
	labelOpen = "raa/v1/pair-open"
	labelAck  = "raa/v1/pair-ack"
	labelSAS  = "raa/v1/sas"
)

func mac(nonce []byte, label string, fields ...[]byte) []byte {
	h := hmac.New(sha256.New, nonce)
	h.Write([]byte(label))
	for _, f := range fields {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(f)))
		h.Write(n[:])
		h.Write(f)
	}
	return h.Sum(nil)
}

// openProof proves the joiner holds the invite.
func openProof(nonce []byte, joiner identity.NodeID, joinerPub ed25519.PublicKey) []byte {
	return mac(nonce, labelOpen, []byte(joiner.Raw()), joinerPub)
}

// ackProof proves the inviter holds the invite too, and binds the answer to
// the specific joiner.
func ackProof(nonce []byte, inviter identity.NodeID, inviterPub ed25519.PublicKey, joiner identity.NodeID, joinerPub ed25519.PublicKey) []byte {
	return mac(nonce, labelAck, []byte(inviter.Raw()), inviterPub, []byte(joiner.Raw()), joinerPub)
}

// SAS derives the short code both humans compare.
//
// It covers every element that must match, so a man in the middle -- who would
// have to run two different sessions -- produces two different codes.
func SAS(nonce []byte, inviter identity.NodeID, inviterPub ed25519.PublicKey, joiner identity.NodeID, joinerPub ed25519.PublicKey) string {
	raw := mac(nonce, labelSAS, []byte(inviter.Raw()), inviterPub, []byte(joiner.Raw()), joinerPub)
	enc := identity.EncodeBase32(raw[:6])
	if len(enc) < 6 {
		return enc
	}
	s := enc[:6]
	return strings.ToUpper(s[:3] + "-" + s[3:])
}
