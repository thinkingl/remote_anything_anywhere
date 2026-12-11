// Package lockfile provides an exclusive advisory lock over a node's data
// root.
//
// One identity must never run twice: nonce reuse and conflicting tunnel state
// would break the security model, so the second process fails fast instead of
// corrupting the first.
package lockfile

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// Lock is a held exclusive lock.
type Lock struct {
	f    *os.File
	path string
}

// ErrHeld is returned when another process already holds the lock.
var ErrHeld = errors.New("lockfile: already held by another process")

// Acquire takes an exclusive non-blocking lock on path, creating it if needed.
//
// The file is written with the current PID so the failure message can name the
// offending process.
func Acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lockfile: open %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		heldBy := "another process"
		if raw, readErr := os.ReadFile(path); readErr == nil {
			if pid := parsePID(raw); pid > 0 {
				heldBy = "pid " + strconv.Itoa(pid)
			}
		}
		f.Close()
		return nil, fmt.Errorf("%w: %s (%s)", ErrHeld, path, heldBy)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &Lock{f: f, path: path}, nil
}

func parsePID(raw []byte) int {
	pid := 0
	for _, b := range raw {
		if b < '0' || b > '9' {
			break
		}
		pid = pid*10 + int(b-'0')
	}
	return pid
}

// Path reports the file backing the lock.
func (l *Lock) Path() string { return l.path }

// Close releases the lock. It is safe to call once.
func (l *Lock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	closeErr := l.f.Close()
	l.f = nil
	if err != nil {
		return fmt.Errorf("lockfile: unlock %s: %w", l.path, err)
	}
	return closeErr
}
