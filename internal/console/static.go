package console

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/thinkingl/remote_anything_anywhere/web"
)

// tokenPlaceholder is replaced per request. The bundle therefore ships with no
// secret in it, and the same binary can serve any node.
const tokenPlaceholder = "__RAA_TOKEN__"

// staticHandler serves the built console and injects the token into the page.
func staticHandler(token string) (http.Handler, error) {
	dist, err := fs.Sub(web.FS, "dist")
	if err != nil {
		return nil, fmt.Errorf("console: embedded assets: %w", err)
	}

	rawIndex, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return nil, fmt.Errorf("console: embedded index.html: %w", err)
	}
	index := bytes.ReplaceAll(rawIndex, []byte(tokenPlaceholder), []byte(htmlEscape(token)))

	files := http.FileServer(http.FS(dist))
	mux := http.NewServeMux()
	mux.Handle("GET /assets/", files)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The page is personalised with a secret, so it must never be cached
		// by a shared cache or restored from one.
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(index)
	})
	return mux, nil
}

// htmlEscape keeps the token safe inside an attribute.
func htmlEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&#39;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// securityHeaders applies a conservative policy: the console only loads its
// own assets and only talks to its own origin.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}
