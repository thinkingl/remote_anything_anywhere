// Package console is the node's local management API.
//
// It binds to loopback only and requires a bearer token. That is not a strong
// boundary against other processes of the same user -- they can read the token
// file -- and the design says so rather than pretending otherwise: the real
// isolation is the operating system's user boundary, and cluster
// authentication in v1.1 is the second lock.
package console

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
)

// tokenBytes is the entropy behind a console token.
const tokenBytes = 32

var tokenEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// LoadOrCreateToken reads path, generating and writing a token if absent.
func LoadOrCreateToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		if token := strings.TrimSpace(string(raw)); token != "" {
			return token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("console: read token: %w", err)
	}

	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("console: generate token: %w", err)
	}
	token := tokenEncoding.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("console: write token: %w", err)
	}
	return token, nil
}

// RequireLoopback rejects any listen address that is not loopback.
//
// This is checked rather than merely documented: a console reachable from the
// network would expose node administration to anyone who can read the token
// file, which is a very different threat model.
func RequireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("console: invalid address %q: %w", addr, err)
	}
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return nil
	default:
		return fmt.Errorf("console: refusing to listen on %q; the console must be loopback-only", host)
	}
}

// tokenMiddleware enforces the bearer token and, for state-changing requests,
// an Origin check that blocks cross-site form posts.
func tokenMiddleware(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := checkOrigin(r); err != nil {
				writeError(w, http.StatusForbidden, err)
				return
			}
		}
		got := r.Header.Get("X-RAA-Token")
		if got == "" {
			got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="raa"`)
			writeError(w, http.StatusUnauthorized, errors.New("missing or invalid console token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func checkOrigin(r *http.Request) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil // non-browser clients do not send it
	}
	host := r.Host
	if strings.HasSuffix(origin, "://"+host) || origin == "http://"+host {
		return nil
	}
	return fmt.Errorf("cross-origin request rejected")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
