package jobs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneArtifactsKeepsNewestAndStagedFiles(t *testing.T) {
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "artifacts")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	for i, name := range []string{"upg-old1", "upg-old2", "upg-keep1", "upg-keep2", "upg-keep3"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "linux-amd64"), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		mod := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(dir, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	// A staged binary an operator placed for discovery must survive.
	staged := filepath.Join(root, "raa-linux-amd64")
	if err := os.WriteFile(staged, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	PruneArtifacts(dataDir, 3)

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = true
	}
	for _, gone := range []string{"upg-old1", "upg-old2"} {
		if got[gone] {
			t.Errorf("%s should have been pruned", gone)
		}
	}
	for _, kept := range []string{"upg-keep1", "upg-keep2", "upg-keep3", "raa-linux-amd64"} {
		if !got[kept] {
			t.Errorf("%s should be kept", kept)
		}
	}
}

func TestPruneArtifactsKeepsAllWhenFewerThanKeep(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "artifacts", "upg-only")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	PruneArtifacts(dataDir, 3)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the only job directory was removed: %v", err)
	}
}
