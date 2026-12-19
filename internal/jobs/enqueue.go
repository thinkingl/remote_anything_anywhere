package jobs

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// EnqueueClusterUpgrade records an upgrade job and returns its id.
//
// Artifacts are given as goos/goarch → path. They are copied into the data
// directory so the worker does not depend on files that happened to exist when
// the job was created.
func EnqueueClusterUpgrade(st *store.Store, self identity.NodeID, dataDir, version, via string, artifacts map[string]string, waitSeconds int) (string, error) {
	if version == "" {
		return "", fmt.Errorf("jobs: an upgrade needs a version")
	}
	if len(artifacts) == 0 {
		return "", fmt.Errorf("jobs: an upgrade needs at least one artifact")
	}

	jobID := "upg-" + randomSuffix()
	dir := filepath.Join(dataDir, "artifacts", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	spec := Spec{Version: version, Via: via, WaitSeconds: waitSeconds, Artifacts: map[string]Artifact{}}
	for key, path := range artifacts {
		body, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("jobs: read artifact %s: %w", path, err)
		}
		dst := filepath.Join(dir, sanitize(key))
		if err := os.WriteFile(dst, body, 0o755); err != nil {
			return "", err
		}
		sum := sha256.Sum256(body)
		spec.Artifacts[key] = Artifact{Path: dst, Sha256: hex.EncodeToString(sum[:])}
	}

	peers, err := st.ListPeers()
	if err != nil {
		return "", err
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })
	var steps []store.StepSpec
	for _, p := range peers {
		if p.Relation != store.RelationCluster || p.NodeID == self {
			continue
		}
		steps = append(steps, store.StepSpec{NodeID: p.NodeID.Raw(), Kind: "peer"})
	}
	// Self last: this step may stop the process running the job.
	steps = append(steps, store.StepSpec{NodeID: self.Raw(), Kind: "self"})

	body, _ := json.Marshal(spec)
	if err := st.CreateJob(jobID, KindClusterUpgrade, string(body), steps); err != nil {
		return "", err
	}
	// Every job copies its artifacts into the data directory, which is how
	// the worker can keep going after the enqueuing process dies. Nothing
	// ever removed them, so after enough upgrades the disk filled and the
	// next enqueue failed with no space left. Keep only the newest few.
	PruneArtifacts(dataDir, DefaultArtifactKeep)
	return jobID, nil
}

// DefaultArtifactKeep is how many job artifact directories survive. Three
// covers the running job, one being retried and one just finished.
const DefaultArtifactKeep = 3

// PruneArtifacts removes the oldest <data>/artifacts/upg-* directories,
// keeping the newest keep. Files staged for discovery (raa-<os>-<arch>) are
// left alone: the operator put them there.
func PruneArtifacts(dataDir string, keep int) {
	if keep <= 0 {
		keep = DefaultArtifactKeep
	}
	root := filepath.Join(dataDir, "artifacts")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type dir struct {
		name string
		mod  time.Time
	}
	var dirs []dir
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "upg-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, dir{name: e.Name(), mod: info.ModTime()})
	}
	if len(dirs) <= keep {
		return
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].mod.After(dirs[j].mod) })
	for _, d := range dirs[keep:] {
		_ = os.RemoveAll(filepath.Join(root, d.name))
	}
}

// DiscoverArtifacts looks for binaries in the conventional directory:
// <data>/artifacts/raa-<goos>-<goarch>.
func DiscoverArtifacts(dataDir string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(dataDir, "artifacts"))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		for _, goos := range []string{"linux", "darwin", "windows"} {
			for _, arch := range []string{"amd64", "arm64", "arm"} {
				for _, suffix := range []string{"", "v7"} {
					key := goos + "/" + arch
					if name == "raa-"+goos+"-"+arch+suffix {
						out[key] = filepath.Join(dataDir, "artifacts", name)
					}
				}
			}
		}
	}
	return out
}

// LocalArch is this node's own artifact key.
func LocalArch() string { return runtime.GOOS + "/" + runtime.GOARCH }

func sanitize(key string) string {
	out := make([]byte, 0, len(key))
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c == '/' || c == '\\' {
			c = '-'
		}
		out = append(out, c)
	}
	return string(out)
}

func randomSuffix() string {
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
