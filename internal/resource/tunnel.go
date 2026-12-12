package resource

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"
)

// Tunnel forwards a TCP connection to a fixed local endpoint.
//
// The target is configured by the node owner, never by the peer: a
// peer-chosen destination would turn the resource into a port scanner and an
// open proxy.
type Tunnel struct {
	ID         string
	Title      string
	Visibility Visibility
	Target     string
	// DialTimeout bounds the local connection attempt.
	DialTimeout time.Duration
}

// NewTunnel validates the target and returns a resource for it.
func NewTunnel(id, title, target string, vis Visibility) (*Tunnel, error) {
	if _, _, err := net.SplitHostPort(target); err != nil {
		return nil, fmt.Errorf("resource: tunnel target %q is not host:port", target)
	}
	if vis == "" {
		vis = VisibleGranted
	}
	return &Tunnel{
		ID:          id,
		Title:       title,
		Visibility:  vis,
		Target:      target,
		DialTimeout: 10 * time.Second,
	}, nil
}

// Kind implements Resource.
func (t *Tunnel) Kind() string { return "net.tunnel" }

// Describe implements Resource.
func (t *Tunnel) Describe() Manifest {
	return Manifest{
		ID:         t.ID,
		Kind:       t.Kind(),
		Title:      t.Title,
		Visibility: t.Visibility,
		Operations: []string{"connect"},
	}
}

// Serve implements Resource. The session must be in raw mode.
func (t *Tunnel) Serve(ctx context.Context, sess *Session) error {
	if sess.Operation != "connect" {
		return fmt.Errorf("resource: %s does not support %q", t.Kind(), sess.Operation)
	}
	if sess.In == nil {
		return fmt.Errorf("resource: tunnel needs a bidirectional session")
	}

	dialer := net.Dialer{Timeout: t.DialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", t.Target)
	if err != nil {
		// Coarse on purpose: the peer should not learn what is listening.
		return fmt.Errorf("resource: target is not reachable")
	}
	defer conn.Close()

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(conn, sess.In)
		_ = conn.Close()
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(sess.Out, conn)
		done <- struct{}{}
	}()
	<-done
	return nil
}
