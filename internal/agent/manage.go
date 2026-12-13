package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/upgradehelper"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// maxArtifact bounds an upgrade payload. A node binary is ~15 MB; refuse
// anything absurd rather than fill the disk.
const maxArtifact = 128 << 20

// handleManage runs a management operation requested by a cluster member.
//
// Management and upgrade are the same mechanism on purpose: the upgrade is one
// operation on a channel that other operations can share, rather than a
// separate privileged path.
func (a *Agent) handleManage(ctx context.Context, link transport.Link, stream transport.Stream, req *raav1.ManageRequest) {
	peer := link.PeerInfo().NodeID
	p, err := a.Node.Store.GetPeer(peer)
	if err != nil || p.Relation != store.RelationCluster {
		_ = wire.WriteFrame(stream, &raav1.ManageReply{Ok: false, Error: "only cluster members may manage this node"})
		return
	}

	switch req.GetOp() {
	case "upgrade":
		a.handleUpgrade(stream, req)
	default:
		_ = wire.WriteFrame(stream, &raav1.ManageReply{Ok: false, Error: fmt.Sprintf("unknown operation %q", req.GetOp())})
	}
}

func (a *Agent) handleUpgrade(stream transport.Stream, req *raav1.ManageRequest) {
	reply := func(ok bool, errText, detail string) {
		_ = wire.WriteFrame(stream, &raav1.ManageReply{Ok: ok, Error: errText, Detail: detail})
	}

	tmp, err := os.CreateTemp("", "raa-upgrade-*")
	if err != nil {
		reply(false, "cannot create a temporary file", "")
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	hash := sha256.New()
	var total int64
	for {
		var chunk raav1.ManageChunk
		if err := wire.ReadFrame(stream, &chunk); err != nil {
			reply(false, "artifact transfer interrupted", "")
			return
		}
		if len(chunk.GetData()) > 0 {
			if _, err := tmp.Write(chunk.GetData()); err != nil {
				reply(false, "cannot write the artifact", "")
				return
			}
			hash.Write(chunk.GetData())
			total += int64(len(chunk.GetData()))
			if total > maxArtifact {
				reply(false, "artifact is larger than the limit", "")
				return
			}
		}
		if chunk.GetLast() {
			break
		}
	}

	got := hex.EncodeToString(hash.Sum(nil))
	if got != req.GetSha256() {
		a.audit("manage.upgrade", "denied", "digest mismatch")
		reply(false, "artifact digest mismatch", "")
		return
	}
	if err := tmp.Sync(); err != nil {
		reply(false, "cannot flush the artifact", "")
		return
	}

	detail, err := a.install(tmp.Name())
	if err != nil {
		a.audit("manage.upgrade", "error", err.Error())
		reply(false, err.Error(), "")
		return
	}
	a.audit("manage.upgrade", "ok", req.GetVersion()+" "+detail)
	reply(true, "", detail)

	// Restart only after the reply is written: both paths end this process.
	if detail == "installed" {
		time.Sleep(150 * time.Millisecond)
		a.restartAfterUpgrade()
	}
}

// install puts the artifact in place, or stages it when the binary is not
// writable. Staging is reported honestly: a silent failure would look like a
// successful upgrade that never happens.
func (a *Agent) install(tmpPath string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", errors.New("cannot locate the running binary")
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	stageDir := filepath.Join(a.DataDir, "upgrade")
	if !writableDir(filepath.Dir(exe)) {
		if err := os.MkdirAll(stageDir, 0o755); err != nil {
			return "", fmt.Errorf("neither %s nor the data directory is writable", filepath.Dir(exe))
		}
		target := filepath.Join(stageDir, "raa.new")
		if err := copyFile(tmpPath, target, 0o755); err != nil {
			return "", err
		}
		return "staged at " + target + "; restart required", nil
	}

	backup := exe + ".previous"
	_ = os.Remove(backup)
	if err := copyFile(exe, backup, 0o755); err != nil {
		return "", fmt.Errorf("cannot keep a rollback copy: %w", err)
	}
	// Rename within the same directory is atomic: a half-written binary never
	// becomes the running one.
	tmpInDir := filepath.Join(filepath.Dir(exe), ".raa-upgrade")
	if err := copyFile(tmpPath, tmpInDir, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmpInDir, exe); err != nil {
		_ = os.Remove(tmpInDir)
		return "", fmt.Errorf("cannot replace the binary: %w", err)
	}
	return "installed", nil
}

// restartAfterUpgrade restarts the node with the new binary.
//
// Two mechanisms, chosen by what actually governs this process:
//
//   - a systemd service, running privileged enough to restart itself, asks
//     systemd to do it;
//   - anything else spawns the helper (this same binary, hidden subcommand),
//     which waits for this process to exit, then execs the new one.
//
// Replacing the running binary without a supervisor that restarts it would
// leave the node down, which is worse than a failed upgrade.
func (a *Agent) restartAfterUpgrade() {
	exe, err := os.Executable()
	if err != nil {
		return
	}

	// A systemd service that restarts on exit needs nothing from us: exiting is
	// the restart, and it needs no privilege. Ask systemd first, so a service
	// that would not come back is not left down.
	if unit := a.serviceUnit(); unit != "" {
		if restartsOnExit(unit) {
			os.Exit(0)
		}
		if os.Geteuid() == 0 {
			cmd := exec.Command("systemctl", "restart", unit)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
			_ = cmd.Start()
			return
		}
	}

	dir, _ := os.Getwd()
	planPath := filepath.Join(os.TempDir(), fmt.Sprintf("raa-upgrade-%d.json", os.Getpid()))
	plan := upgradehelper.Plan{
		PID: os.Getpid(), Exe: exe, Args: os.Args, Env: os.Environ(), Dir: dir,
	}
	if err := upgradehelper.Write(planPath, plan); err != nil {
		return
	}
	cmd := exec.Command(exe, "__upgrade-helper", "--plan", planPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		return
	}
	os.Exit(0)
}

// serviceUnit finds the unit that owns this process: the configured one, or
// the .service name in the cgroup path.
func (a *Agent) serviceUnit() string {
	if a.Unit != "" {
		return a.Unit
	}
	body, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range bytes.Split(body, []byte("\n")) {
		idx := bytes.Index(line, []byte("/"))
		_ = idx
		for _, field := range bytes.Split(line, []byte("/")) {
			if bytes.HasSuffix(field, []byte(".service")) {
				return string(bytes.TrimSpace(field))
			}
		}
	}
	return ""
}

// restartsOnExit reports whether systemd will bring the unit back if it exits.
func restartsOnExit(unit string) bool {
	out, err := exec.Command("systemctl", "show", "-p", "Restart", "--value", unit).Output()
	if err != nil {
		return false
	}
	policy := string(bytes.TrimSpace(out))
	return policy != "" && policy != "no"
}

// underSystemd reports whether this process is a systemd service.
func underSystemd() bool {
	if os.Getenv("INVOCATION_ID") != "" {
		return true
	}
	body, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && bytes.Contains(body, []byte(".service"))
}

func (a *Agent) audit(action, result, detail string) {
	_, _ = a.Node.Store.AppendAudit(store.AuditEntry{
		Actor: a.Node.ID.ID.Raw(), Target: a.Node.ID.ID.Raw(),
		Action: action, Result: result, Detail: detail,
	})
}

func writableDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".raa-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
