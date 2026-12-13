// Package upgradehelper restarts a node that is not supervised by systemd.
//
// A process cannot replace the binary it is running and then continue: the
// file is mapped. So the upgrade spawns this helper *before* it exits; the
// helper waits for the old process to go away, then execs the new binary with
// the same arguments. It is the same executable, invoked with a hidden
// subcommand, so no second artifact has to be shipped.
package upgradehelper

import (
	"encoding/json"
	"fmt"
	"os"
	"syscall"
	"time"
)

// Plan is what the exiting process leaves for its helper.
type Plan struct {
	PID  int      `json:"pid"`
	Exe  string   `json:"exe"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

// Write stores the plan.
func Write(path string, p Plan) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o600)
}

// Read loads the plan.
func Read(path string) (Plan, error) {
	var p Plan
	body, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(body, &p)
	return p, err
}

// Run waits for the parent to exit, then replaces this process with the node.
//
// Waiting matters: execing while the old process still holds the instance lock
// would make the new one exit on startup, and the node would stay down.
func Run(planPath string) error {
	p, err := Read(planPath)
	if err != nil {
		return err
	}
	_ = os.Remove(planPath)

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(p.PID) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if p.Dir != "" {
		_ = os.Chdir(p.Dir)
	}
	// Exec replaces this process: the node keeps its identity, and a supervisor
	// that only tracks the original PID sees continuity.
	return syscall.Exec(p.Exe, p.Args, p.Env)
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// Signal 0 checks for existence without touching the process.
	return syscall.Kill(pid, 0) == nil
}

// Logf appends a line to path; used when the helper has nowhere else to report.
func Logf(path, format string, args ...any) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, time.Now().Format(time.RFC3339)+" "+format+"\n", args...)
}
