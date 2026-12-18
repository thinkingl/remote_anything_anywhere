package diag

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestRingKeepsTheMostRecentEvents(t *testing.T) {
	dir := t.TempDir()
	l := Init(dir)
	for i := 0; i < ringSize+50; i++ {
		l.Add(Entry{Time: fmt.Sprint(i), Kind: "link", Node: "peer", Detail: fmt.Sprintf("e%d", i)})
	}
	got := Recent(5)
	if len(got) != 5 {
		t.Fatalf("recent = %d, want 5", len(got))
	}
	if got[4].Detail != fmt.Sprintf("e%d", ringSize+49) {
		t.Fatalf("last = %q", got[4].Detail)
	}
}

func TestEventsSurviveReopen(t *testing.T) {
	dir := t.TempDir()
	l := Init(dir)
	l.Add(Entry{Time: "t1", Kind: "relay", Detail: "paired"})
	l.Add(Entry{Time: "t2", Kind: "dial", Detail: "failed", Err: "timeout"})

	// A new process reads the same file.
	entries, err := ReadFile(filepath.Join(dir, "diag.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[1].Err != "timeout" {
		t.Fatalf("entries = %+v", entries)
	}

	l2 := &Logger{path: filepath.Join(dir, "diag.jsonl")}
	l2.load()
	if got := l2.Recent(10); len(got) != 2 {
		t.Fatalf("reloaded %d entries, want 2", len(got))
	}
}

func TestAddIsNoOpWithoutInit(t *testing.T) {
	// A unit test or a one-shot CLI command may never call Init.
	old := current
	current = nil
	defer func() { current = old }()
	Add("link", "peer", "x", errors.New("nope")) // must not panic
	if Recent(1) != nil {
		t.Fatal("expected no entries")
	}
}
