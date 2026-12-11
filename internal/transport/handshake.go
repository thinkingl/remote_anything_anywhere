package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/quic-go/quic-go"
	"google.golang.org/protobuf/proto"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
)

const (
	// ProtocolVersion is the control-protocol version. It lives inside the
	// encrypted stream, never in a plaintext header.
	ProtocolVersion  uint32 = 1
	nonceSize               = 32
	maxFrameSize            = 64 << 10
	handshakeTimeout        = 10 * time.Second
)

// ErrHandshake is returned for any handshake failure. Callers get one opaque
// error on purpose: a peer probing for the exact reason learns nothing.
var ErrHandshake = errors.New("transport: handshake rejected")

func serverHandshake(ctx context.Context, qc *quic.Conn, id *identity.Identity) (Peer, error) {
	pub, err := peerKey(qc.ConnectionState().TLS)
	if err != nil {
		return Peer{}, err
	}

	stream, err := qc.AcceptStream(ctx)
	if err != nil {
		return Peer{}, fmt.Errorf("transport: accept control stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(handshakeTimeout))

	var hello raav1.Hello
	if err := readMessage(stream, &hello); err != nil {
		return Peer{}, fmt.Errorf("transport: read hello: %w", err)
	}
	peer, err := validateHello(&hello, pub)
	if err != nil {
		return Peer{}, err
	}

	serverNonce := make([]byte, nonceSize)
	if _, err := rand.Read(serverNonce); err != nil {
		return Peer{}, fmt.Errorf("transport: server nonce: %w", err)
	}
	ack := &raav1.HelloAck{
		ProtocolVersion: ProtocolVersion,
		NodeId:          id.ID.Raw(),
		PublicKey:       id.Public,
		Nonce:           serverNonce,
		Proof:           id.Sign(ackPayload(hello.GetNonce(), serverNonce)),
	}
	if err := writeMessage(stream, ack); err != nil {
		return Peer{}, fmt.Errorf("transport: write ack: %w", err)
	}
	return peer, nil
}

func clientHandshake(ctx context.Context, qc *quic.Conn, id *identity.Identity) (Peer, error) {
	pub, err := peerKey(qc.ConnectionState().TLS)
	if err != nil {
		return Peer{}, err
	}

	stream, err := qc.OpenStreamSync(ctx)
	if err != nil {
		return Peer{}, fmt.Errorf("transport: open control stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(handshakeTimeout))

	clientNonce := make([]byte, nonceSize)
	if _, err := rand.Read(clientNonce); err != nil {
		return Peer{}, fmt.Errorf("transport: client nonce: %w", err)
	}
	hello := &raav1.Hello{
		ProtocolVersion: ProtocolVersion,
		NodeId:          id.ID.Raw(),
		PublicKey:       id.Public,
		Nonce:           clientNonce,
	}
	if err := writeMessage(stream, hello); err != nil {
		return Peer{}, fmt.Errorf("transport: write hello: %w", err)
	}

	var ack raav1.HelloAck
	if err := readMessage(stream, &ack); err != nil {
		return Peer{}, fmt.Errorf("transport: read ack: %w", err)
	}
	peer, err := validateAck(&ack, pub, clientNonce)
	if err != nil {
		return Peer{}, err
	}
	return peer, nil
}

func validateHello(hello *raav1.Hello, certPub []byte) (Peer, error) {
	if hello.GetProtocolVersion() != ProtocolVersion {
		return Peer{}, fmt.Errorf("%w: unsupported protocol version %d", ErrHandshake, hello.GetProtocolVersion())
	}
	if !bytes.Equal(hello.GetPublicKey(), certPub) {
		return Peer{}, fmt.Errorf("%w: claimed key does not match the TLS certificate", ErrHandshake)
	}
	peerID, err := identity.ParseNodeID(hello.GetNodeId())
	if err != nil {
		return Peer{}, fmt.Errorf("%w: malformed node id", ErrHandshake)
	}
	if derived := identity.DeriveNodeID(certPub); derived != peerID {
		return Peer{}, fmt.Errorf("%w: node id does not match the key", ErrHandshake)
	}
	if len(hello.GetNonce()) != nonceSize {
		return Peer{}, fmt.Errorf("%w: malformed nonce", ErrHandshake)
	}
	return Peer{
		NodeID:    peerID,
		PublicKey: append([]byte(nil), certPub...),
		Features:  append([]string(nil), hello.GetFeatures()...),
	}, nil
}

func validateAck(ack *raav1.HelloAck, certPub []byte, clientNonce []byte) (Peer, error) {
	if ack.GetProtocolVersion() != ProtocolVersion {
		return Peer{}, fmt.Errorf("%w: unsupported protocol version %d", ErrHandshake, ack.GetProtocolVersion())
	}
	if !bytes.Equal(ack.GetPublicKey(), certPub) {
		return Peer{}, fmt.Errorf("%w: ack key does not match the TLS certificate", ErrHandshake)
	}
	peerID, err := identity.ParseNodeID(ack.GetNodeId())
	if err != nil {
		return Peer{}, fmt.Errorf("%w: malformed node id", ErrHandshake)
	}
	if derived := identity.DeriveNodeID(certPub); derived != peerID {
		return Peer{}, fmt.Errorf("%w: node id does not match the key", ErrHandshake)
	}
	if len(ack.GetNonce()) != nonceSize {
		return Peer{}, fmt.Errorf("%w: malformed nonce", ErrHandshake)
	}
	if !identity.Verify(certPub, ackPayload(clientNonce, ack.GetNonce()), ack.GetProof()) {
		return Peer{}, fmt.Errorf("%w: bad proof of key possession", ErrHandshake)
	}
	return Peer{
		NodeID:    peerID,
		PublicKey: append([]byte(nil), certPub...),
	}, nil
}

func ackPayload(clientNonce, serverNonce []byte) []byte {
	h := sha256.New()
	h.Write([]byte("raa/v1/ack"))
	h.Write(clientNonce)
	h.Write(serverNonce)
	return h.Sum(nil)
}

func writeMessage(w io.Writer, m proto.Message) error {
	body, err := proto.Marshal(m)
	if err != nil {
		return fmt.Errorf("transport: marshal: %w", err)
	}
	if len(body) > maxFrameSize {
		return fmt.Errorf("transport: message of %d bytes exceeds the limit", len(body))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
	if _, err := w.Write(hdr[:]); err != nil {
		return fmt.Errorf("transport: write header: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("transport: write body: %w", err)
	}
	return nil
}

func readMessage(r io.Reader, m proto.Message) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("transport: read header: %w", err)
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > maxFrameSize {
		return fmt.Errorf("transport: frame of %d bytes exceeds the limit", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("transport: read body: %w", err)
	}
	if err := proto.Unmarshal(body, m); err != nil {
		return fmt.Errorf("transport: unmarshal: %w", err)
	}
	return nil
}
