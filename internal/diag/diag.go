// Package diag keeps a short, durable history of what a node did on its
// connections.
//
// Network problems are rarely reproducible after the fact: by the time a
// human looks, the failing path works again. Keeping the last few hundred
// events in a file on disk lets both ends be compared after the fact -- what
// the node tried, what it got back, and when.
package diag

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry is one diagnostic event.
type Entry struct {
	Time   string `json:"t"`
	Kind   string `json:"k"`              // link | relay | dial | call | pair | mesh | job
	Node   string `json:"node,omitempty"` // the peer this is about
	Detail string `json:"d,omitempty"`
	Err    string `json:"e,omitempty"`
}

const (
	// ringSize is how many events are kept in memory and on disk. Enough to
	// cover a long flaky evening, small enough to read in one screen.
	ringSize = 400
	// maxFileBytes caps the file; once exceeded it is rewritten with the
	// current ring so it cannot grow without bound.
	maxFileBytes = 512 << 10
)

// Logger is a ring of recent events, mirrored to a file.
type Logger struct {
	mu   sync.Mutex
	path string
	ring []Entry
}

var (
	mu      sync.RWMutex
	current *Logger
)

// Init opens the log for a data root. Called once per process.
func Init(dataDir string) *Logger {
	l := &Logger{path: filepath.Join(dataDir, "diag.jsonl")}
	l.load()
	mu.Lock()
	current = l
	mu.Unlock()
	return l
}

// Add appends one event using the process-wide logger (no-op when Init was
// never called, e.g. in unit tests).
func Add(kind, node, detail string, err error) {
	mu.RLock()
	l := current
	mu.RUnlock()
	if l == nil {
		return
	}
	e := Entry{Time: time.Now().UTC().Format(time.RFC3339Nano), Kind: kind, Node: node, Detail: detail}
	if err != nil {
		e.Err = err.Error()
	}
	l.Add(e)
}

// Add appends one event.
func (l *Logger) Add(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ring = append(l.ring, e)
	if len(l.ring) > ringSize {
		l.ring = l.ring[len(l.ring)-ringSize:]
	}
	body, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(body, '\n'))
	_ = f.Close()
	if fi, err := os.Stat(l.path); err == nil && fi.Size() > maxFileBytes {
		l.rewrite()
	}
}

// rewrite persists just the ring.
func (l *Logger) rewrite() {
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for _, e := range l.ring {
		body, err := json.Marshal(e)
		if err != nil {
			continue
		}
		_, _ = w.Write(append(body, '\n'))
	}
	_ = w.Flush()
	_ = f.Close()
	_ = os.Rename(tmp, l.path)
}

// load reads the tail of an existing file.
func (l *Logger) load() {
	f, err := os.Open(l.path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 8<<10), 64<<10)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			continue
		}
		l.ring = append(l.ring, e)
	}
	if len(l.ring) > ringSize {
		l.ring = l.ring[len(l.ring)-ringSize:]
	}
}

// Recent returns the last n events, oldest first.
func Recent(n int) []Entry {
	mu.RLock()
	l := current
	mu.RUnlock()
	if l == nil {
		return nil
	}
	return l.Recent(n)
}

// Recent returns the last n events.
func (l *Logger) Recent(n int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.ring) {
		n = len(l.ring)
	}
	out := make([]Entry, n)
	copy(out, l.ring[len(l.ring)-n:])
	return out
}

// ReadFile loads a saved diagnostic file (used by the CLI when it cannot ask
// the running daemon).
func ReadFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 8<<10), 64<<10)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	return out, sc.Err()
}
