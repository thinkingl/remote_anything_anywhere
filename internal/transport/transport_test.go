package transport

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

func newIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatalf("generate identity: %v", err)
	}
	return id
}

func startServer(t *testing.T, id *identity.Identity) *Server {
	t.Helper()
	srv, err := Listen("127.0.0.1:0", id)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

func TestHandshakeEstablishesMutualIdentity(t *testing.T) {
	serverID := newIdentity(t)
	clientID := newIdentity(t)
	srv := startServer(t, serverID)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	type accepted struct {
		conn Link
		err  error
	}
	done := make(chan accepted, 1)
	go func() {
		conn, err := srv.Accept(ctx)
		done <- accepted{conn, err}
	}()

	client, err := Dial(ctx, srv.Addr().String(), clientID)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	if got, want := client.PeerInfo().NodeID, serverID.ID; got != want {
		t.Fatalf("client saw peer %s, want %s", got, want)
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("accept: %v", res.err)
	}
	defer res.conn.Close()

	if got, want := res.conn.PeerInfo().NodeID, clientID.ID; got != want {
		t.Fatalf("server saw peer %s, want %s", got, want)
	}
}

func TestListenerResolvesEphemeralPort(t *testing.T) {
	srv := startServer(t, newIdentity(t))
	if port := srv.Addr().(*net.UDPAddr).Port; port == 0 {
		t.Fatal("listener bound to port 0 but did not resolve it")
	}
}

func TestValidateHelloRejectsMismatchedClaims(t *testing.T) {
	id := newIdentity(t)
	other := newIdentity(t)
	nonce := make([]byte, nonceSize)

	base := func() *raav1.Hello {
		return &raav1.Hello{
			ProtocolVersion: ProtocolVersion,
			NodeId:          id.ID.Raw(),
			PublicKey:       id.Public,
			Nonce:           nonce,
		}
	}

	if _, err := validateHello(base(), id.Public); err != nil {
		t.Fatalf("well-formed hello rejected: %v", err)
	}

	tests := map[string]func(h *raav1.Hello){
		"node id from another identity": func(h *raav1.Hello) { h.NodeId = other.ID.Raw() },
		"key from another identity":     func(h *raav1.Hello) { h.PublicKey = other.Public },
		"unsupported version":           func(h *raav1.Hello) { h.ProtocolVersion = ProtocolVersion + 1 },
		"short nonce":                   func(h *raav1.Hello) { h.Nonce = nonce[:8] },
		"unparseable node id":           func(h *raav1.Hello) { h.NodeId = "nonsense" },
	}
	for name, mutate := range tests {
		h := base()
		mutate(h)
		if _, err := validateHello(h, id.Public); err == nil {
			t.Fatalf("%s: hello was accepted", name)
		}
	}
}

func TestValidateAckRejectsForgedProof(t *testing.T) {
	id := newIdentity(t)
	clientNonce := make([]byte, nonceSize)
	clientNonce[0] = 1
	serverNonce := make([]byte, nonceSize)
	serverNonce[0] = 0x42

	build := func(proof []byte) *raav1.HelloAck {
		return &raav1.HelloAck{
			ProtocolVersion: ProtocolVersion,
			NodeId:          id.ID.Raw(),
			PublicKey:       id.Public,
			Nonce:           serverNonce,
			Proof:           proof,
		}
	}

	good := build(id.Sign(ackPayload(clientNonce, serverNonce)))
	if _, err := validateAck(good, id.Public, clientNonce); err != nil {
		t.Fatalf("well-formed ack rejected: %v", err)
	}

	// The same ack must not validate in a different session: that is what
	// stops a recorded ack from being replayed into a new one.
	if _, err := validateAck(good, id.Public, make([]byte, nonceSize)); err == nil {
		t.Fatal("ack replayed into a different session was accepted")
	}

	forged := build(make([]byte, len(good.GetProof())))
	forged.Proof[len(forged.Proof)-1] = 0xff
	if _, err := validateAck(forged, id.Public, clientNonce); err == nil {
		t.Fatal("ack with a forged proof was accepted")
	}
}

func TestTCPLinkMultiplexesStreams(t *testing.T) {
	serverID := newIdentity(t)
	clientID := newIdentity(t)

	srv, err := ListenTCP("127.0.0.1:0", serverID)
	if err != nil {
		t.Fatalf("ListenTCP: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	accepted := make(chan Link, 1)
	go func() {
		link, err := srv.Accept(ctx)
		if err != nil {
			accepted <- nil
			return
		}
		accepted <- link
	}()

	client, err := DialTCP(ctx, srv.Addr().String(), clientID)
	if err != nil {
		t.Fatalf("DialTCP: %v", err)
	}
	defer client.Close()

	if got, want := client.PeerInfo().NodeID, serverID.ID; got != want {
		t.Fatalf("client saw %s, want %s", got, want)
	}
	if client.Mode() != "tcp" {
		t.Fatalf("mode = %q", client.Mode())
	}

	var serverLink Link
	select {
	case serverLink = <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept")
	}
	if serverLink == nil {
		t.Fatal("server accept failed")
	}
	defer serverLink.Close()
	if got, want := serverLink.PeerInfo().NodeID, clientID.ID; got != want {
		t.Fatalf("server saw %s, want %s", got, want)
	}

	// The server takes the single stream, the client writes a frame into it.
	echo := make(chan string, 1)
	go func() {
		stream, err := serverLink.AcceptStream(ctx)
		if err != nil {
			echo <- ""
			return
		}
		buf := make([]byte, 4)
		_, _ = io.ReadFull(stream, buf)
		echo <- string(buf)
	}()

	stream, err := client.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if _, err := stream.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := <-echo; got != "ping" {
		t.Fatalf("server read %q", got)
	}

	// The link multiplexes: a second stream carries its own data, independent
	// of the first.
	echo2 := make(chan string, 1)
	go func() {
		stream, err := serverLink.AcceptStream(ctx)
		if err != nil {
			echo2 <- ""
			return
		}
		buf := make([]byte, 4)
		_, _ = io.ReadFull(stream, buf)
		echo2 <- string(buf)
	}()

	second, err := client.OpenStream(ctx)
	if err != nil {
		t.Fatalf("second OpenStream: %v", err)
	}
	if _, err := second.Write([]byte("pong")); err != nil {
		t.Fatalf("write on second stream: %v", err)
	}
	if got := <-echo2; got != "pong" {
		t.Fatalf("second stream read %q", got)
	}
}
