package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// A mux carries many logical streams over one byte stream.
//
// The TCP fallback has exactly one stream per connection. Without a mux, every
// logical stream would need its own connection, and a caller could not treat
// TCP and QUIC links the same way. This makes the transport's promise uniform:
// a link can always open a stream.
const (
	muxOpen  = 1
	muxData  = 2
	muxClose = 3
	// maxMuxPayload keeps one frame well below the wire limit.
	maxMuxPayload = 32 << 10
)

// muxConn multiplexes streams over a single connection.
type muxConn struct {
	conn netConn

	mu      sync.Mutex
	streams map[uint32]*muxStream
	nextID  uint32
	accept  chan *muxStream

	closeOnce sync.Once
	done      chan struct{}
	err       error
}

// netConn is the underlying byte stream; an interface so tests can use pipes.
type netConn interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

type muxStream struct {
	id  uint32
	m   *muxConn
	in  chan []byte
	buf []byte

	mu     sync.Mutex
	closed bool
	// onClose is called when the peer closes the stream.
	onClose func()
}

func newMux(conn netConn) *muxConn {
	m := &muxConn{
		conn:    conn,
		streams: map[uint32]*muxStream{},
		accept:  make(chan *muxStream, 64),
		done:    make(chan struct{}),
	}
	go m.readLoop()
	return m
}

func (m *muxConn) readLoop() {
	var hdr [7]byte
	for {
		if _, err := io.ReadFull(m.conn, hdr[:]); err != nil {
			m.fail(err)
			return
		}
		id := binary.BigEndian.Uint32(hdr[0:4])
		kind := hdr[4]
		n := int(binary.BigEndian.Uint16(hdr[5:7]))
		var payload []byte
		if n > 0 {
			payload = make([]byte, n)
			if _, err := io.ReadFull(m.conn, payload); err != nil {
				m.fail(err)
				return
			}
		}

		m.mu.Lock()
		s := m.streams[id]
		m.mu.Unlock()

		switch kind {
		case muxOpen:
			if s != nil {
				continue
			}
			ns := &muxStream{id: id, m: m, in: make(chan []byte, 16)}
			m.mu.Lock()
			m.streams[id] = ns
			m.mu.Unlock()
			select {
			case m.accept <- ns:
			case <-m.done:
				return
			}
		case muxData:
			if s == nil {
				continue
			}
			select {
			case s.in <- payload:
			case <-m.done:
				return
			}
		case muxClose:
			if s == nil {
				continue
			}
			s.closeFromPeer()
			m.mu.Lock()
			delete(m.streams, id)
			m.mu.Unlock()
		}
	}
}

func (m *muxConn) fail(err error) {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.err = err
		m.mu.Unlock()
		close(m.done)
	})
}

func (m *muxConn) writeFrame(id uint32, kind byte, payload []byte) error {
	if len(payload) > maxMuxPayload {
		return fmt.Errorf("transport: mux payload of %d bytes exceeds the limit", len(payload))
	}
	var hdr [7]byte
	binary.BigEndian.PutUint32(hdr[0:4], id)
	hdr[4] = kind
	binary.BigEndian.PutUint16(hdr[5:7], uint16(len(payload)))
	// One writer at a time: interleaved frames would corrupt the stream.
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.conn.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := m.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// OpenStream starts a new logical stream.
func (m *muxConn) OpenStream(ctx context.Context) (*muxStream, error) {
	select {
	case <-m.done:
		return nil, io.EOF
	default:
	}
	m.mu.Lock()
	m.nextID++
	id := m.nextID
	s := &muxStream{id: id, m: m, in: make(chan []byte, 16)}
	m.streams[id] = s
	m.mu.Unlock()
	if err := m.writeFrame(id, muxOpen, nil); err != nil {
		return nil, err
	}
	return s, nil
}

// AcceptStream waits for the peer to open one.
func (m *muxConn) AcceptStream(ctx context.Context) (*muxStream, error) {
	select {
	case s := <-m.accept:
		return s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.done:
		return nil, io.EOF
	}
}

// Close ends the whole mux.
func (m *muxConn) Close() error {
	m.fail(io.EOF)
	return m.conn.Close()
}

func (s *muxStream) Read(p []byte) (int, error) {
	if len(s.buf) > 0 {
		n := copy(p, s.buf)
		s.buf = s.buf[n:]
		return n, nil
	}
	select {
	case chunk, ok := <-s.in:
		if !ok {
			return 0, io.EOF
		}
		s.buf = chunk
		n := copy(p, s.buf)
		s.buf = s.buf[n:]
		return n, nil
	case <-s.m.done:
		return 0, io.EOF
	}
}

func (s *muxStream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxMuxPayload {
			n = maxMuxPayload
		}
		if err := s.m.writeFrame(s.id, muxData, p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (s *muxStream) SetDeadline(time.Time) error { return s.m.conn.SetDeadline(time.Time{}) }

func (s *muxStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.closeFromPeer()
	s.m.mu.Lock()
	delete(s.m.streams, s.id)
	s.m.mu.Unlock()
	return s.m.writeFrame(s.id, muxClose, nil)
}

func (s *muxStream) closeFromPeer() {
	s.mu.Lock()
	closed := s.closed
	s.closed = true
	s.mu.Unlock()
	if !closed {
		close(s.in)
	}
}

var errNoMux = errors.New("transport: link is closed")
