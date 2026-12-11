package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

const testToken = "TESTTOKEN"

func newTestConfig(t *testing.T) Config {
	t.Helper()
	root := t.TempDir()
	n, err := node.Open(paths.Layout{
		Instance: paths.DefaultInstance,
		DataRoot: root,
		LockFile: filepath.Join(root, "instance.lock"),
		DBFile:   filepath.Join(root, "raa.db"),
	}, node.Options{CreateIdentity: true})
	if err != nil {
		t.Fatalf("open node: %v", err)
	}
	t.Cleanup(func() { n.Close() })

	reg := resource.NewRegistry()
	res, err := resource.NewFSList("files", "Share", t.TempDir(), resource.VisibleGranted)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(res); err != nil {
		t.Fatal(err)
	}
	// Grants need a resource row to reference.
	if err := n.Store.SyncResources([]store.ResourceRecord{
		{ID: "files", Kind: "fs.list", Visibility: "granted", Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	return Config{Node: n, Registry: reg, Version: "test", Token: testToken}
}

func do(t *testing.T, h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("X-RAA-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMissingTokenIsRejected(t *testing.T) {
	h := Handler(newTestConfig(t))
	rec := do(t, h, http.MethodGet, "/api/v1/self", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestWrongTokenIsRejected(t *testing.T) {
	h := Handler(newTestConfig(t))
	rec := do(t, h, http.MethodGet, "/api/v1/self", "not-the-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestBearerHeaderIsAccepted(t *testing.T) {
	cfg := newTestConfig(t)
	h := Handler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/self", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestSelfReportsIdentity(t *testing.T) {
	cfg := newTestConfig(t)
	rec := do(t, Handler(cfg), http.MethodGet, "/api/v1/self", testToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["node_id"] != cfg.Node.ID.ID.Raw() {
		t.Fatalf("node_id = %v", body["node_id"])
	}
	if body["cluster_id"] != cfg.Node.ClusterID {
		t.Fatalf("cluster_id = %v", body["cluster_id"])
	}
}

func TestResourcesListsManifests(t *testing.T) {
	rec := do(t, Handler(newTestConfig(t)), http.MethodGet, "/api/v1/resources", testToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"id":"files"`) {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestSelfDoesNotLeakThePrivateKey(t *testing.T) {
	rec := do(t, Handler(newTestConfig(t)), http.MethodGet, "/api/v1/self", testToken)
	body := rec.Body.String()
	if strings.Contains(strings.ToLower(body), "private") {
		t.Fatalf("self response mentions a private key: %s", body)
	}
	if strings.Contains(body, testToken) {
		t.Fatal("self response echoes the console token")
	}
}

func TestCrossOriginWriteIsRejected(t *testing.T) {
	h := Handler(newTestConfig(t))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/grants", strings.NewReader(`{}`))
	req.Header.Set("X-RAA-Token", testToken)
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestGrantCreationRequiresKnownPeerAndResource(t *testing.T) {
	h := Handler(newTestConfig(t))

	rec := do(t, h, http.MethodPost, "/api/v1/grants", testToken)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty body: status = %d, want 400", rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/grants",
		strings.NewReader(`{"peer_id":"AAAA-BBBB-CCCC-DDDD","resource_id":"files"}`))
	req.Header.Set("X-RAA-Token", testToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown peer: status = %d, want 400", rec.Code)
	}
}

func TestAuditLimitIsValidated(t *testing.T) {
	h := Handler(newTestConfig(t))
	for _, q := range []string{"0", "-1", "1001", "abc"} {
		rec := do(t, h, http.MethodGet, "/api/v1/audit?limit="+q, testToken)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("limit=%s: status = %d, want 400", q, rec.Code)
		}
	}
	rec := do(t, h, http.MethodGet, "/api/v1/audit?limit=5", testToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid limit: status = %d", rec.Code)
	}
}

func TestRequireLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:7421", "localhost:7421", "[::1]:7421"} {
		if err := RequireLoopback(addr); err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:7421", "192.168.1.5:7421", "[::]:7421"} {
		if err := RequireLoopback(addr); err == nil {
			t.Fatalf("%s was accepted", addr)
		}
	}
}

func TestLoadOrCreateTokenIsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.token")
	first, err := LoadOrCreateToken(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("token changed between reads")
	}
	if len(first) < 32 {
		t.Fatalf("token is too short: %d chars", len(first))
	}
}
