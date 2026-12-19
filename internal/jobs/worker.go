// Package jobs executes durable jobs recorded in the store.
//
// The worker advances rows; it never holds a plan in memory. A step found
// running after a crash is retried, which is safe because every step is judged
// by the target's reported version rather than by a belief about what was sent.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/peer"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/upgrade"
)

// KindClusterUpgrade is the job kind this worker understands.
const KindClusterUpgrade = "cluster_upgrade"

// Artifact is one architecture's payload.
type Artifact struct {
	Path   string `json:"path"`
	Sha256 string `json:"sha256"`
}

// Spec is the inputs of a cluster upgrade, stored with the job.
type Spec struct {
	Version     string              `json:"version"`
	Via         string              `json:"via,omitempty"`
	WaitSeconds int                 `json:"wait_seconds,omitempty"`
	Artifacts   map[string]Artifact `json:"artifacts"`
}

// Worker advances jobs.
type Worker struct {
	ID      *identity.Identity
	Store   *store.Store
	Version string
	DataDir string
	Unit    string
	// Links returns every live connection to a peer. A node behind NAT keeps
	// a connection to the relay; the relay uses it here.
	Links func(identity.NodeID) []transport.Link
	// Poll is how often the queue is checked; zero means two seconds.
	Poll time.Duration
}

// Run polls for work until the context ends.
func (w *Worker) Run(ctx context.Context) {
	poll := w.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.runOnce(ctx)
		}
	}
}

func (w *Worker) runOnce(ctx context.Context) {
	job, ok, err := w.Store.NextJob()
	if err != nil || !ok {
		return
	}
	if job.Kind != KindClusterUpgrade {
		_ = w.Store.SetJobState(job.ID, store.JobFailed, "unknown job kind "+job.Kind)
		return
	}
	if job.State == store.JobPending {
		_ = w.Store.SetJobState(job.ID, store.JobRunning, "")
	}

	var spec Spec
	if err := json.Unmarshal([]byte(job.Spec), &spec); err != nil {
		_ = w.Store.SetJobState(job.ID, store.JobFailed, "unreadable spec: "+err.Error())
		return
	}
	_, steps, err := w.Store.LoadJob(job.ID)
	if err != nil {
		return
	}

	for _, step := range steps {
		if step.State == store.StepDone || step.State == store.StepSkipped {
			continue
		}
		// Cancellation takes effect between steps: a push already in flight is
		// allowed to finish rather than aborted mid-transfer.
		if cur, _, err := w.Store.LoadJob(job.ID); err == nil && cur.State == store.JobCanceled {
			return
		}
		if step.Kind == "self" {
			w.runSelf(job, spec, step) // may exit the process
		} else if err := w.runPeer(ctx, job, spec, step); err != nil {
			_ = w.Store.SetStepState(job.ID, step.Idx, store.StepFailed, err.Error(), false)
			_ = w.Store.SetJobState(job.ID, store.JobFailed, fmt.Sprintf("%s: %v", step.NodeID, err))
			return
		}
	}
	_ = w.Store.SetJobState(job.ID, store.JobDone, "")
}

func (w *Worker) runPeer(ctx context.Context, job store.Job, spec Spec, step store.JobStep) error {
	p, err := w.Store.GetPeer(mustParse(step.NodeID))
	if err != nil {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepSkipped, "unknown peer", false)
		return nil
	}
	_ = w.Store.SetStepState(job.ID, step.Idx, store.StepRunning, "dialing", true)

	peer := peer.New(p.NodeID, spec.Via, w.Links, func(ctx context.Context) (transport.Link, error) {
		return upgrade.Dial(ctx, w.ID, p, spec.Via)
	})

	info, err := peer.Info(ctx)
	if err != nil {
		// Unreachable is skipped, not fatal: a cluster with one offline node
		// must still be upgradeable.
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepSkipped, "unreachable: "+err.Error(), false)
		return nil
	}
	if info.GetVersion() == spec.Version {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepDone, "already at "+spec.Version, false)
		return nil
	}

	key := info.GetGoos() + "/" + info.GetGoarch()
	art, ok := spec.Artifacts[key]
	if !ok {
		return fmt.Errorf("no artifact for %s", key)
	}
	payload, err := os.ReadFile(art.Path)
	if err != nil {
		return fmt.Errorf("read artifact: %w", err)
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != art.Sha256 {
		return fmt.Errorf("artifact for %s does not match its recorded digest", key)
	}

	// A push is idempotent (the artifact is staged under a temp name and
	// swapped in), so retry the transfer: links on a bad network fail
	// mid-write, and a failed step stops the whole upgrade job.
	var detail string
	var upErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		detail, upErr = peer.Upgrade(ctx, payload, spec.Version)
		if upErr == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if upErr != nil {
		return upErr
	}
	if detail != "installed" {
		return fmt.Errorf("not installed: %s", detail)
	}
	_ = w.Store.SetStepState(job.ID, step.Idx, store.StepRunning, "installed, waiting for restart", false)

	wait := time.Duration(spec.WaitSeconds) * time.Second
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		got, err := peer.Info(ctx)
		if err == nil && got.GetVersion() == spec.Version {
			_ = w.Store.SetStepState(job.ID, step.Idx, store.StepDone, "upgraded to "+spec.Version, false)
			return nil
		}
	}
	return fmt.Errorf("did not come back at %s within %s", spec.Version, wait)
}

// runSelf upgrades this node, last. It may exit; the restarted process reads
// the same job and marks the step done because its own version now matches.
func (w *Worker) runSelf(job store.Job, spec Spec, step store.JobStep) {
	if w.Version == spec.Version {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepDone, "already at "+spec.Version, false)
		return
	}
	key := runtime.GOOS + "/" + runtime.GOARCH
	art, ok := spec.Artifacts[key]
	if !ok {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepFailed, "no artifact for "+key, false)
		_ = w.Store.SetJobState(job.ID, store.JobFailed, "no artifact for "+key)
		return
	}
	payload, err := os.ReadFile(art.Path)
	if err != nil {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepFailed, err.Error(), false)
		_ = w.Store.SetJobState(job.ID, store.JobFailed, err.Error())
		return
	}
	tmp, err := os.CreateTemp("", "raa-self-upgrade-*")
	if err != nil {
		_ = w.Store.SetJobState(job.ID, store.JobFailed, err.Error())
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		_ = w.Store.SetJobState(job.ID, store.JobFailed, err.Error())
		return
	}
	tmp.Close()

	detail, err := upgrade.Install(tmp.Name(), w.DataDir)
	if err != nil || detail != "installed" {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepFailed, fmt.Sprintf("%v %s", err, detail), false)
		_ = w.Store.SetJobState(job.ID, store.JobFailed, fmt.Sprintf("%v %s", err, detail))
		return
	}
	// Record the intent before exiting, so the restarted process knows this
	// step was in flight rather than never started.
	_ = w.Store.SetStepState(job.ID, step.Idx, store.StepRunning, "installed, restarting", false)
	upgrade.RestartSelf(w.Unit)
}

func mustParse(raw string) identity.NodeID {
	id, _ := identity.ParseNodeID(raw)
	return id
}
