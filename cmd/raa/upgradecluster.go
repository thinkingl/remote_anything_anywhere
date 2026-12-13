package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/jobs"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// enqueueClusterUpgrade records the job and lets the running node execute it.
//
// The CLI does not perform the upgrade itself: it writes the task down, which
// is what lets the work continue if the orchestrating process dies -- including
// when the last step upgrades that very process.
func enqueueClusterUpgrade(layout paths.Layout, version string, artifacts stringList, via string, waitSeconds int, follow bool, timeout time.Duration, stdout, stderr io.Writer) int {
	id, st, err := openStoreWithoutLock(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer st.Close()

	jobID := "upg-" + randomSuffix()
	dir := filepath.Join(layout.DataRoot, "artifacts", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	spec := jobs.Spec{Version: version, Via: via, WaitSeconds: waitSeconds, Artifacts: map[string]jobs.Artifact{}}
	for _, entry := range artifacts {
		key, path, ok := splitArtifact(entry)
		if !ok {
			fmt.Fprintf(stderr, "raa: --artifact %q is not goos/goarch=path\n", entry)
			return 2
		}
		body, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "raa: read %s: %v\n", path, err)
			return 1
		}
		dst := filepath.Join(dir, strings.ReplaceAll(key, "/", "-"))
		if err := os.WriteFile(dst, body, 0o755); err != nil {
			fmt.Fprintf(stderr, "raa: store artifact: %v\n", err)
			return 1
		}
		sum := sha256.Sum256(body)
		spec.Artifacts[key] = jobs.Artifact{Path: dst, Sha256: hex.EncodeToString(sum[:])}
	}

	peers, err := st.ListPeers()
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })

	var steps []store.StepSpec
	for _, p := range peers {
		if p.Relation != store.RelationCluster || p.NodeID == id.ID {
			continue
		}
		steps = append(steps, store.StepSpec{NodeID: p.NodeID.Raw(), Kind: "peer"})
	}
	// Self last: this is the step that may stop the process running the job.
	steps = append(steps, store.StepSpec{NodeID: id.ID.Raw(), Kind: "self"})

	body, _ := json.Marshal(spec)
	if err := st.CreateJob(jobID, jobs.KindClusterUpgrade, string(body), steps); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "job %s queued: %d steps, target %s\n", jobID, len(steps), version)

	if !follow {
		fmt.Fprintln(stdout, "the node executes it while running; see `raa job show "+jobID+"`")
		return 0
	}
	return followJob(st, jobID, timeout, stdout, stderr)
}

// followJob reports progress until the job finishes or the timeout expires.
func followJob(st *store.Store, jobID string, timeout time.Duration, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	last := map[int]string{}
	for {
		job, steps, err := st.LoadJob(jobID)
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		for _, s := range steps {
			line := s.State + " " + s.Detail
			if last[s.Idx] != line {
				fmt.Fprintf(stdout, "  %-2d %-20s %-9s %s\n", s.Idx, s.NodeID, s.State, s.Detail)
				last[s.Idx] = line
			}
		}
		switch job.State {
		case store.JobDone:
			fmt.Fprintf(stdout, "job %s done\n", jobID)
			return 0
		case store.JobFailed:
			fmt.Fprintf(stderr, "job %s failed: %s\n", jobID, job.Error)
			return 1
		}
		select {
		case <-ctx.Done():
			fmt.Fprintf(stderr, "raa: job %s still running; check later with `raa job show %s`\n", jobID, jobID)
			return 1
		case <-time.After(2 * time.Second):
		}
	}
}

func cmdJob(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	_, st, err := openStoreWithoutLock(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer st.Close()

	if len(args) == 0 || args[0] == "list" {
		list, err := st.ListJobs()
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		if len(list) == 0 {
			fmt.Fprintln(stdout, "no jobs")
			return 0
		}
		for _, j := range list {
			fmt.Fprintf(stdout, "%s  %-16s %-8s %s\n", j.ID, j.Kind, j.State, j.Error)
		}
		return 0
	}

	switch args[0] {
	case "show":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: raa job show <id>")
			return 2
		}
		job, steps, err := st.LoadJob(args[1])
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s %s %s\n", job.ID, job.Kind, job.State)
		if job.Error != "" {
			fmt.Fprintf(stdout, "  error: %s\n", job.Error)
		}
		for _, s := range steps {
			fmt.Fprintf(stdout, "  %-2d %-20s %-9s %s\n", s.Idx, s.NodeID, s.State, s.Detail)
		}
		return 0
	case "cancel":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: raa job cancel <id>")
			return 2
		}
		if err := st.SetJobState(args[1], store.JobCanceled, "canceled by operator"); err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "canceled")
		return 0
	}
	fmt.Fprintf(stderr, "raa: unknown job command %q\n", args[0])
	return 2
}

func splitArtifact(entry string) (key, path string, ok bool) {
	for i := 0; i < len(entry); i++ {
		if entry[i] == '=' {
			return entry[:i], entry[i+1:], true
		}
	}
	return "", "", false
}

func randomSuffix() string {
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
