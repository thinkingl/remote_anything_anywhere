// Package paths resolves where a node keeps its state.
//
// Nothing is hardcoded to a home directory: every path derives from a data
// root that callers can inject. That is what makes running two instances on
// one host — and running tests in parallel — possible at all.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultInstance is the instance name used when none is given.
const DefaultInstance = "default"

// EnvDataDir is the environment variable consulted before the default root.
const EnvDataDir = "RAA_DATA_DIR"

var instanceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Options are the inputs to Resolve. All fields are optional.
type Options struct {
	// DataDir is the highest-precedence override (--data-dir).
	DataDir string
	// Instance selects a named instance (--instance). Empty means default.
	Instance string
	// Getenv allows tests to inject the environment; nil means os.Getenv.
	Getenv func(string) string
}

// Layout is the resolved set of paths for one instance.
type Layout struct {
	Instance string
	DataRoot string
	// ConfigFile is where the instance's TOML config lives.
	ConfigFile string
	// EndpointFile records the addresses actually bound at startup.
	EndpointFile string
	// LockFile serialises access to DataRoot.
	LockFile string
	// DBFile is the SQLite database.
	DBFile string
	// ConsoleTokenFile holds the local console bearer token.
	ConsoleTokenFile string
}

// Resolve computes the layout for an instance.
//
// Precedence, highest first:
//  1. opts.DataDir (--data-dir)
//  2. RAA_DATA_DIR
//  3. opts.Instance (--instance NAME → <default>/instances/NAME)
//  4. the XDG default
func Resolve(opts Options) (Layout, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	instance := opts.Instance
	if instance == "" {
		instance = DefaultInstance
	}
	if !instanceRE.MatchString(instance) {
		return Layout{}, fmt.Errorf("paths: invalid instance name %q (want [a-z0-9][a-z0-9_-]{0,31})", instance)
	}

	root := strings.TrimSpace(opts.DataDir)
	if root == "" {
		root = strings.TrimSpace(getenv(EnvDataDir))
	}
	if root != "" {
		abs, err := filepath.Abs(root)
		if err != nil {
			return Layout{}, fmt.Errorf("paths: resolve data dir: %w", err)
		}
		return layoutFor(instance, abs, getenv), nil
	}

	base, err := DefaultDataRoot(getenv)
	if err != nil {
		return Layout{}, err
	}
	// The default instance stays at the root so single-instance users never
	// have to migrate when named instances are introduced.
	if instance != DefaultInstance {
		base = filepath.Join(base, "instances", instance)
	}
	return layoutFor(instance, base, getenv), nil
}

func layoutFor(instance, root string, getenv func(string) string) Layout {
	return Layout{
		Instance:         instance,
		DataRoot:         root,
		ConfigFile:       filepath.Join(configHome(getenv), "raa", instance+".toml"),
		EndpointFile:     filepath.Join(root, "endpoint.json"),
		LockFile:         filepath.Join(root, "instance.lock"),
		DBFile:           filepath.Join(root, "raa.db"),
		ConsoleTokenFile: filepath.Join(root, "console.token"),
	}
}

// configHome is separated out so tests can override it via XDG_CONFIG_HOME in
// the environment rather than through a global.
func configHome(getenv func(string) string) string {
	if dir := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); dir != "" && filepath.IsAbs(dir) {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".config")
}

// DefaultDataRoot returns $XDG_DATA_HOME/raa, falling back to
// ~/.local/share/raa when XDG_DATA_HOME is unset or relative (the XDG spec
// says a relative value must be ignored).
func DefaultDataRoot(getenv func(string) string) (string, error) {
	if dir := strings.TrimSpace(getenv("XDG_DATA_HOME")); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "raa"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("paths: locate home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "raa"), nil
}

// EnsureLayout creates the directories an instance needs.
func EnsureLayout(l Layout) error {
	if l.DataRoot == "" {
		return errors.New("paths: empty data root")
	}
	if err := os.MkdirAll(l.DataRoot, 0o700); err != nil {
		return fmt.Errorf("paths: create %s: %w", l.DataRoot, err)
	}
	// MkdirAll does not tighten pre-existing directories.
	if err := os.Chmod(l.DataRoot, 0o700); err != nil {
		return fmt.Errorf("paths: chmod %s: %w", l.DataRoot, err)
	}
	return nil
}
