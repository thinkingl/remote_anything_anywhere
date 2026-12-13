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
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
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

// open returns a usable connection to a peer and what it reports.
//
// Existing connections are tried first, because a NATed node can only be
// reached on a connection it opened. Each candidate is tried in turn: a
// half-closed link must not make an online node look offline. A freshly dialled
// link is owned by the caller and must be closed; an existing one is shared.
func (w *Worker) open(ctx context.Context, p store.Peer, via string) (transport.Link, *raav1.InfoReply, bool, error) {
	var lastErr error
	if w.Links != nil {
		for _, link := range w.Links(p.NodeID) {
			info, err := upgrade.FetchInfo(ctx, link)
			if err == nil {
				return link, info, false, nil
			}
			lastErr = err
		}
	}
	link, err := upgrade.Dial(ctx, w.ID, p, via)
	if err != nil {
		if lastErr != nil {
			return nil, nil, false, fmt.Errorf("%v; %w", lastErr, err)
		}
		return nil, nil, false, err
	}
	info, err := upgrade.FetchInfo(ctx, link)
	if err != nil {
		link.Close()
		return nil, nil, false, err
	}
	return link, info, true, nil
}

func (w *Worker) runPeer(ctx context.Context, job store.Job, spec Spec, step store.JobStep) error {
	p, err := w.Store.GetPeer(mustParse(step.NodeID))
	if err != nil {
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepSkipped, "unknown peer", false)
		return nil
	}
	_ = w.Store.SetStepState(job.ID, step.Idx, store.StepRunning, "dialing", true)

	link, info, owned, err := w.open(ctx, p, spec.Via)
	if err != nil {
		// Unreachable is skipped, not fatal: a cluster with one offline node
		// must still be upgradeable.
		_ = w.Store.SetStepState(job.ID, step.Idx, store.StepSkipped, "unreachable: "+err.Error(), false)
		return nil
	}
	if info.GetVersion() == spec.Version {
		if owned {
			link.Close()
		}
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

	detail, err := upgrade.Push(ctx, link, payload, spec.Version)
	if owned {
		link.Close()
	}
	if err != nil {
		return err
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
		l, got, lOwned, err := w.open(ctx, p, spec.Via)
		if lOwned && l != nil {
			l.Close()
		}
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
