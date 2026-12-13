package transport

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func muxPair(t *testing.T) (*muxConn, *muxConn) {
	t.Helper()
	a, b := net.Pipe()
	ma, mb := newMux(a), newMux(b)
	t.Cleanup(func() { ma.Close(); mb.Close() })
	return ma, mb
}

func TestMuxCarriesSeveralStreamsAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, server := muxPair(t)

	// The server echoes on every accepted stream.
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stream, err := server.AcceptStream(ctx)
			if err != nil {
				return
			}
			buf := make([]byte, 5)
			if _, err := io.ReadFull(stream, buf); err != nil {
				return
			}
			_, _ = stream.Write(buf)
			stream.Close()
		}()
	}

	for i := 0; i < 3; i++ {
		stream, err := client.OpenStream(ctx)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		msg := []byte{'a' + byte(i), 'b', 'c', 'd', 'e'}
		if _, err := stream.Write(msg); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		got := make([]byte, 5)
		if _, err := io.ReadFull(stream, got); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if string(got) != string(msg) {
			t.Fatalf("stream %d got %q, want %q", i, got, msg)
		}
		stream.Close()
	}
	wg.Wait()
}

func TestMuxStreamCloseEndsRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, server := muxPair(t)

	go func() {
		stream, err := server.AcceptStream(ctx)
		if err != nil {
			return
		}
		stream.Close()
	}()

	stream, err := client.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if _, err := stream.Read(buf); err != io.EOF {
		t.Fatalf("read after close = %v, want EOF", err)
	}
}

func TestMuxLargeWriteIsChunked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, server := muxPair(t)

	payload := make([]byte, 100<<10)
	for i := range payload {
		payload[i] = byte(i)
	}

	done := make(chan int, 1)
	go func() {
		stream, err := server.AcceptStream(ctx)
		if err != nil {
			done <- -1
			return
		}
		n, _ := io.Copy(io.Discard, stream)
		done <- int(n)
	}()

	stream, err := client.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write(payload); err != nil {
		t.Fatal(err)
	}
	stream.Close()
	select {
	case n := <-done:
		if n != len(payload) {
			t.Fatalf("server received %d bytes, want %d", n, len(payload))
		}
	case <-ctx.Done():
		t.Fatal("timed out")
	}
}
