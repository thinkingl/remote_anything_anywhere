package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Job states. A job is written before it runs, so the process that executes it
// can die and the next one can pick it up from here.
const (
	JobPending  = "pending"
	JobRunning  = "running"
	JobDone     = "done"
	JobFailed   = "failed"
	JobCanceled = "canceled"
)

// Step states.
const (
	StepPending = "pending"
	StepRunning = "running"
	StepDone    = "done"
	StepSkipped = "skipped"
	StepFailed  = "failed"
)

// Job is one durable unit of work.
type Job struct {
	ID        string
	Kind      string
	State     string
	Spec      string
	Error     string
	CreatedAt int64
	UpdatedAt int64
}

// JobStep is one node's part of a job.
type JobStep struct {
	JobID     string
	Idx       int
	NodeID    string
	Kind      string // peer | self
	State     string
	Attempts  int
	Detail    string
	UpdatedAt int64
}

// StepSpec describes a step at creation time.
type StepSpec struct {
	NodeID string
	Kind   string
}

// CreateJob writes a job and its steps in one transaction.
//
// The job exists in the database before anything acts on it: that is the whole
// point. A crash between steps leaves a resumable record rather than a half-done
// change nobody can see.
func (s *Store) CreateJob(id, kind, spec string, steps []StepSpec) error {
	if id == "" {
		return errors.New("store: job needs an id")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	now := Now()
	if _, err := tx.Exec(
		`INSERT INTO jobs (id, kind, state, spec, error, created_at, updated_at) VALUES (?, ?, ?, ?, '', ?, ?)`,
		id, kind, JobPending, spec, now, now,
	); err != nil {
		tx.Rollback()
		return fmt.Errorf("store: create job: %w", err)
	}
	for i, step := range steps {
		if _, err := tx.Exec(
			`INSERT INTO job_steps (job_id, idx, node_id, kind, state, attempts, detail, updated_at) VALUES (?, ?, ?, ?, ?, 0, '', ?)`,
			id, i, step.NodeID, step.Kind, StepPending, now,
		); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: create job step %d: %w", i, err)
		}
	}
	return tx.Commit()
}

// NextJob returns the oldest unfinished job.
func (s *Store) NextJob() (Job, bool, error) {
	row := s.db.QueryRow(`
		SELECT id, kind, state, spec, error, created_at, updated_at
		FROM jobs WHERE state IN (?, ?) ORDER BY created_at, id LIMIT 1`,
		JobPending, JobRunning)
	var j Job
	err := row.Scan(&j.ID, &j.Kind, &j.State, &j.Spec, &j.Error, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

// LoadJob returns a job and its steps in order.
func (s *Store) LoadJob(id string) (Job, []JobStep, error) {
	var j Job
	err := s.db.QueryRow(`
		SELECT id, kind, state, spec, error, created_at, updated_at FROM jobs WHERE id = ?`, id).
		Scan(&j.ID, &j.Kind, &j.State, &j.Spec, &j.Error, &j.CreatedAt, &j.UpdatedAt)
	if err != nil {
		return j, nil, err
	}
	rows, err := s.db.Query(`
		SELECT job_id, idx, node_id, kind, state, attempts, detail, updated_at
		FROM job_steps WHERE job_id = ? ORDER BY idx`, id)
	if err != nil {
		return j, nil, err
	}
	defer rows.Close()
	var steps []JobStep
	for rows.Next() {
		var st JobStep
		if err := rows.Scan(&st.JobID, &st.Idx, &st.NodeID, &st.Kind, &st.State, &st.Attempts, &st.Detail, &st.UpdatedAt); err != nil {
			return j, nil, err
		}
		steps = append(steps, st)
	}
	return j, steps, rows.Err()
}

// ListJobs returns every job, newest first.
func (s *Store) ListJobs() ([]Job, error) {
	rows, err := s.db.Query(`
		SELECT id, kind, state, spec, error, created_at, updated_at FROM jobs ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.Kind, &j.State, &j.Spec, &j.Error, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SetJobState moves a job to a new state.
func (s *Store) SetJobState(id, state, errText string) error {
	_, err := s.db.Exec(`UPDATE jobs SET state = ?, error = ?, updated_at = ? WHERE id = ?`,
		state, errText, Now(), id)
	return err
}

// SetStepState moves a step and records what happened.
func (s *Store) SetStepState(jobID string, idx int, state, detail string, bumpAttempts bool) error {
	q := `UPDATE job_steps SET state = ?, detail = ?, updated_at = ? WHERE job_id = ? AND idx = ?`
	args := []any{state, detail, Now(), jobID, idx}
	if bumpAttempts {
		q = `UPDATE job_steps SET state = ?, detail = ?, updated_at = ?, attempts = attempts + 1 WHERE job_id = ? AND idx = ?`
	}
	_, err := s.db.Exec(q, args...)
	return err
}
