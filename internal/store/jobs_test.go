package store

import (
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestJobIsDurableBeforeExecution(t *testing.T) {
	st := openTemp(t)

	steps := []StepSpec{{NodeID: "A", Kind: "peer"}, {NodeID: "B", Kind: "peer"}, {NodeID: "self", Kind: "self"}}
	if err := st.CreateJob("job-1", "cluster_upgrade", `{"version":"1"}`, steps); err != nil {
		t.Fatalf("create: %v", err)
	}

	job, got, err := st.LoadJob("job-1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if job.State != JobPending {
		t.Fatalf("state = %q, want pending", job.State)
	}
	if len(got) != 3 {
		t.Fatalf("steps = %d, want 3", len(got))
	}
	for i, s := range got {
		if s.Idx != i || s.State != StepPending || s.Attempts != 0 {
			t.Fatalf("step %d = %+v", i, s)
		}
	}
}

func TestJobStepProgressIsRecorded(t *testing.T) {
	st := openTemp(t)
	if err := st.CreateJob("job-1", "cluster_upgrade", "{}", []StepSpec{{NodeID: "A", Kind: "peer"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobState("job-1", JobRunning, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStepState("job-1", 0, StepRunning, "installing", true); err != nil {
		t.Fatal(err)
	}
	_, steps, err := st.LoadJob("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].State != StepRunning || steps[0].Attempts != 1 || steps[0].Detail != "installing" {
		t.Fatalf("step = %+v", steps[0])
	}
}

func TestNextJobSkipsFinishedJobs(t *testing.T) {
	st := openTemp(t)
	if err := st.CreateJob("a", "cluster_upgrade", "{}", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateJob("b", "cluster_upgrade", "{}", nil); err != nil {
		t.Fatal(err)
	}
	job, ok, err := st.NextJob()
	if err != nil || !ok || job.ID != "a" {
		t.Fatalf("first = %v %v %v", job, ok, err)
	}
	if err := st.SetJobState("a", JobDone, ""); err != nil {
		t.Fatal(err)
	}
	job, ok, err = st.NextJob()
	if err != nil || !ok || job.ID != "b" {
		t.Fatalf("second = %v %v %v", job, ok, err)
	}
	if err := st.SetJobState("b", JobFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.NextJob(); ok {
		t.Fatal("returned a finished job")
	}
}

func TestMigrationsAreChecksummed(t *testing.T) {
	st := openTemp(t)
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(migrations) {
		t.Fatalf("recorded %d migrations, want %d", n, len(migrations))
	}
	// Editing a released migration must be detected on the next open.
	st.db.Exec(`UPDATE schema_migrations SET checksum = 'deadbeef' WHERE version = 1`)
	st.Close()
	if _, err := Open(st.Path()); err == nil {
		t.Fatal("open accepted a modified migration")
	}
}
