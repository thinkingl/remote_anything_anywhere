package resource

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestTunnelForwardsBidirectionalBytes(t *testing.T) {
	// A stand-in for sshd: echo everything with a prefix.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				n, _ := c.Read(buf)
				_, _ = c.Write(append([]byte("echo:"), buf[:n]...))
			}(conn)
		}
	}()

	tun, err := NewTunnel("ssh", "test", ln.Addr().String(), VisibleGranted)
	if err != nil {
		t.Fatalf("NewTunnel: %v", err)
	}

	client, server := net.Pipe()
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		_ = tun.Serve(ctx, &Session{Operation: "connect", In: server, Out: server})
		server.Close()
	}()

	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 64)
	n, err := client.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got, want := string(buf[:n]), "echo:ping"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTunnelRejectsBadTarget(t *testing.T) {
	if _, err := NewTunnel("ssh", "test", "not-a-host-port", VisibleGranted); err == nil {
		t.Fatal("accepted a malformed target")
	}
}

func TestTunnelRequiresConnectOperation(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	tun, _ := NewTunnel("ssh", "test", ln.Addr().String(), VisibleGranted)

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	if err := tun.Serve(context.Background(), &Session{Operation: "read", In: server, Out: server}); err == nil {
		t.Fatal("accepted a non-connect operation")
	}
	_, _ = io.Discard.Write(nil)
}
