package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "raa.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMissingFileIsNotAnErrorByDefault(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.toml"), false)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Shares) != 0 || cfg.Listen != "" {
		t.Fatalf("expected an empty config, got %+v", cfg)
	}
}

func TestMissingFileIsAnErrorWhenRequired(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.toml"), true); err == nil {
		t.Fatal("a required missing file was accepted")
	}
}

func TestParsesAShare(t *testing.T) {
	path := writeTemp(t, `
data_dir = "/var/lib/raa"
listen = "0.0.0.0:7420"
console = "127.0.0.1:7421"

[[share]]
id = "files"
path = "/srv/data"
title = "Shared directory"
visibility = "granted"
`)
	cfg, err := Load(path, true)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DataDir != "/var/lib/raa" || cfg.Listen != "0.0.0.0:7420" {
		t.Fatalf("top-level fields: %+v", cfg)
	}
	if len(cfg.Shares) != 1 {
		t.Fatalf("shares = %+v", cfg.Shares)
	}
	if s := cfg.Shares[0]; s.ID != "files" || s.Path != "/srv/data" || s.Visibility != "granted" {
		t.Fatalf("share = %+v", s)
	}
}

func TestRejectsDuplicateShareIDs(t *testing.T) {
	path := writeTemp(t, `
[[share]]
id = "files"
path = "/a"

[[share]]
id = "files"
path = "/b"
`)
	_, err := Load(path, true)
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("got %v, want a duplicate id error", err)
	}
}

func TestRejectsShareWithoutPath(t *testing.T) {
	path := writeTemp(t, `
[[share]]
id = "files"
`)
	if _, err := Load(path, true); err == nil {
		t.Fatal("a share without a path was accepted")
	}
}

func TestRejectsUnknownVisibility(t *testing.T) {
	path := writeTemp(t, `
[[share]]
id = "files"
path = "/a"
visibility = "everyone"
`)
	_, err := Load(path, true)
	if err == nil || !strings.Contains(err.Error(), "visibility") {
		t.Fatalf("got %v, want a visibility error", err)
	}
}

func TestRejectsMalformedTOML(t *testing.T) {
	path := writeTemp(t, `this is not toml `)
	if _, err := Load(path, true); err == nil {
		t.Fatal("malformed TOML was accepted")
	}
}
