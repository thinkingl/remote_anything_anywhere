package agent

import (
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

	// Restart only after the reply is written: the restart kills this process.
	if detail == "installed" && a.Unit != "" {
		time.Sleep(150 * time.Millisecond)
		_ = a.restartService()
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

func (a *Agent) restartService() error {
	cmd := exec.Command("systemctl", "restart", a.Unit)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	return cmd.Start()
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
