// Command raa is a node of the Remote Anything Anywhere network.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/lockfile"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
)

// version is stamped at build time: -ldflags "-X main.version=1.2.3".
var version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `raa — remote anything anywhere

Usage:
  raa [global flags] <command>

Commands:
  init        create the data root and generate an identity (idempotent)
  info        print this instance's identity and paths
  version     print the version

Global flags:
  --data-dir <path>   data root (overrides RAA_DATA_DIR and the XDG default)
  --instance <name>   named instance (default: "default")
`

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("raa", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }

	var (
		dataDir  = fs.String("data-dir", "", "data root")
		instance = fs.String("instance", paths.DefaultInstance, "instance name")
	)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cmd := ""
	if fs.NArg() > 0 {
		cmd = fs.Arg(0)
	}
	if cmd == "" {
		fs.Usage()
		return 2
	}

	// Everything except "version" needs a resolved layout.
	if cmd == "version" {
		fmt.Fprintf(stdout, "raa %s\n", version)
		return 0
	}

	layout, err := paths.Resolve(paths.Options{DataDir: *dataDir, Instance: *instance})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	switch cmd {
	case "init":
		return cmdInit(layout, stdout, stderr)
	case "info":
		return cmdInfo(layout, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "raa: unknown command %q\n\n", cmd)
		fs.Usage()
		return 2
	}
}

func cmdInit(layout paths.Layout, stdout, stderr io.Writer) int {
	if err := paths.EnsureLayout(layout); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	lock, err := lockfile.Acquire(layout.LockFile)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer lock.Close()

	id, created, err := identity.LoadOrCreate(layout.DataRoot)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	if created {
		fmt.Fprintf(stdout, "created identity %s\n", id.ID)
	} else {
		fmt.Fprintf(stdout, "identity already exists: %s\n", id.ID)
	}
	fmt.Fprintf(stdout, "data root: %s\n", layout.DataRoot)
	return 0
}

func cmdInfo(layout paths.Layout, stdout, stderr io.Writer) int {
	id, err := identity.Load(layout.DataRoot)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		fmt.Fprintf(stderr, "hint: run `raa init` first\n")
		return 1
	}
	fmt.Fprintf(stdout, "instance:  %s\n", layout.Instance)
	fmt.Fprintf(stdout, "node_id:   %s\n", id.ID)
	fmt.Fprintf(stdout, "public key: %x\n", id.Public)
	fmt.Fprintf(stdout, "data root: %s\n", layout.DataRoot)
	return 0
}
