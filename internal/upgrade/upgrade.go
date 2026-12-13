// Package upgrade holds the primitives a remote upgrade needs: reaching a
// peer, asking what it runs, pushing an artifact, installing it, and
// restarting into it.
//
// They live here rather than in the agent so that both the manage handler and
// the job worker use exactly the same code. An upgrade that behaves
// differently depending on who started it is a bug waiting to happen.
package upgrade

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

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/upgradehelper"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// FetchInfo asks a peer what it runs.
func FetchInfo(ctx context.Context, link transport.Link) (*raav1.InfoReply, error) {
	stream, err := link.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{Kind: &raav1.StreamOpen_Info{Info: &raav1.InfoRequest{}}}); err != nil {
		return nil, err
	}
	var reply raav1.InfoReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

// Push sends an artifact and returns the target's own description of what it did.
func Push(ctx context.Context, link transport.Link, payload []byte, version string) (string, error) {
	stream, err := link.OpenStream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()

	sum := sha256.Sum256(payload)
	req := &raav1.StreamOpen{Kind: &raav1.StreamOpen_Manage{Manage: &raav1.ManageRequest{
		Op: "upgrade", Version: version, Sha256: hex.EncodeToString(sum[:]), Size: int64(len(payload)),
	}}}
	if err := wire.WriteFrame(stream, req); err != nil {
		return "", err
	}
	const chunk = 32 << 10
	for off := 0; off < len(payload); off += chunk {
		end := off + chunk
		if end > len(payload) {
			end = len(payload)
		}
		if err := wire.WriteFrame(stream, &raav1.ManageChunk{Data: payload[off:end], Last: end == len(payload)}); err != nil {
			return "", err
		}
	}
	var reply raav1.ManageReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return "", err
	}
	if !reply.GetOk() {
		return "", fmt.Errorf("refused: %s", reply.GetError())
	}
	return reply.GetDetail(), nil
}

// Dial reaches a peer: directly when its address works, otherwise through the
// relay. The relay cannot relay to itself, so direct must come first.
func Dial(ctx context.Context, id *identity.Identity, p store.Peer, via string) (transport.Link, error) {
	var lastErr error
	if p.LastAddr != "" {
		dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		link, err := transport.DialWithRetryMode(dctx, p.LastAddr, id, transport.ModeAuto, 1)
		cancel()
		if err == nil {
			return link, nil
		}
		lastErr = err
	}
	if via != "" {
		for attempt := 0; attempt < 3; attempt++ {
			link, err := transport.DialRelay(ctx, via, id, p.NodeID)
			if err == nil {
				return link, nil
			}
			lastErr = err
			time.Sleep(2 * time.Second)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no address known")
	}
	return nil, lastErr
}

// Install replaces the running binary, or stages the artifact when the binary
// directory is not writable. Staging is reported, never disguised as success.
func Install(tmpPath, dataDir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", errors.New("cannot locate the running binary")
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	if !WritableDir(filepath.Dir(exe)) {
		stageDir := filepath.Join(dataDir, "upgrade")
		if err := os.MkdirAll(stageDir, 0o755); err != nil {
			return "", fmt.Errorf("neither %s nor the data directory is writable", filepath.Dir(exe))
		}
		target := filepath.Join(stageDir, "raa.new")
		if err := CopyFile(tmpPath, target, 0o755); err != nil {
			return "", err
		}
		return "staged at " + target + "; restart required", nil
	}

	backup := exe + ".previous"
	_ = os.Remove(backup)
	if err := CopyFile(exe, backup, 0o755); err != nil {
		return "", fmt.Errorf("cannot keep a rollback copy: %w", err)
	}
	tmpInDir := filepath.Join(filepath.Dir(exe), ".raa-upgrade")
	if err := CopyFile(tmpPath, tmpInDir, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmpInDir, exe); err != nil {
		_ = os.Remove(tmpInDir)
		return "", fmt.Errorf("cannot replace the binary: %w", err)
	}
	return "installed", nil
}

// RestartSelf restarts the node the way it is actually supervised.
func RestartSelf(unit string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if unit != "" && UnderSystemd() && restartsOnExit(unit) {
		os.Exit(0)
	}
	if unit != "" && UnderSystemd() && os.Geteuid() == 0 {
		cmd := exec.Command("systemctl", "restart", unit)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		_ = cmd.Start()
		return
	}

	dir, _ := os.Getwd()
	planPath := filepath.Join(os.TempDir(), fmt.Sprintf("raa-upgrade-%d.json", os.Getpid()))
	plan := upgradehelper.Plan{PID: os.Getpid(), Exe: exe, Args: os.Args, Env: os.Environ(), Dir: dir}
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

// UnderSystemd reports whether this process is a systemd service.
func UnderSystemd() bool {
	if os.Getenv("INVOCATION_ID") != "" {
		return true
	}
	body, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && bytes.Contains(body, []byte(".service"))
}

func restartsOnExit(unit string) bool {
	out, err := exec.Command("systemctl", "show", "-p", "Restart", "--value", unit).Output()
	if err != nil {
		return false
	}
	policy := string(bytes.TrimSpace(out))
	return policy != "" && policy != "no"
}

// WritableDir reports whether a directory can be written to.
func WritableDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".raa-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

// CopyFile copies src to dst with the given mode, flushing before returning.
func CopyFile(src, dst string, mode os.FileMode) error {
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
