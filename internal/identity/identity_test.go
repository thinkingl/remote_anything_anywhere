package identity

import (
	"crypto/ed25519"
	"testing"
)

func TestDeriveNodeIDIsStableAndKeyed(t *testing.T) {
	pub1, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	id1 := DeriveNodeID(pub1)
	if len(id1) != NodeIDLen {
		t.Fatalf("id length = %d, want %d", len(id1), NodeIDLen)
	}
	if DeriveNodeID(pub1) != id1 {
		t.Fatal("derivation is not deterministic")
	}
	if DeriveNodeID(pub2) == id1 {
		t.Fatal("different keys produced the same id")
	}
}

func TestNodeIDStringGroupsInFours(t *testing.T) {
	id := NodeID("ABCDEFGH12345678")
	if got, want := id.String(), "ABCD-EFGH-1234-5678"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestParseNodeIDNormalisesTranscription(t *testing.T) {
	cases := map[string]string{
		"ABCD-EFGH-1234-5678": "ABCDEFGH12345678",
		"abcdefgh12345678":    "ABCDEFGH12345678",
		"ABCD EFGH 1234 5678": "ABCDEFGH12345678",
		// Crockford confusables: O -> 0, I/L -> 1.
		"0OIl-EFGH-1234-5678": "0011EFGH12345678",
	}
	for in, want := range cases {
		got, err := ParseNodeID(in)
		if err != nil {
			t.Fatalf("ParseNodeID(%q): %v", in, err)
		}
		if string(got) != want {
			t.Fatalf("ParseNodeID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseNodeIDRejectsBodiesOfWrongLength(t *testing.T) {
	for _, in := range []string{"", "ABCD", "ABCDEFGH123456789"} {
		if _, err := ParseNodeID(in); err == nil {
			t.Fatalf("ParseNodeID(%q) accepted an invalid length", in)
		}
	}
}

func TestSignVerify(t *testing.T) {
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("hello")
	sig := id.Sign(msg)
	if !Verify(id.Public, msg, sig) {
		t.Fatal("valid signature rejected")
	}
	if Verify(id.Public, []byte("goodbye"), sig) {
		t.Fatal("signature accepted for a different message")
	}
	other, _ := Generate()
	if Verify(other.Public, msg, sig) {
		t.Fatal("signature accepted under the wrong key")
	}
}

func TestMatches(t *testing.T) {
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if !id.Matches(id.Public) {
		t.Fatal("identity does not match its own public key")
	}
	other, _ := Generate()
	if id.Matches(other.Public) {
		t.Fatal("identity matched an unrelated public key")
	}
}
