// Command raa is a node of the Remote Anything Anywhere network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/lockfile"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// version is stamped at build time: -ldflags "-X main.version=1.2.3".
var version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `raa — remote anything anywhere

Usage:
  raa [global flags] <command> [command flags]

Commands:
  init                create the data root and generate an identity (idempotent)
  info                print this instance's identity and paths
  serve [--listen]    listen for peers and report each authenticated connection
  dial --addr <addr>  connect to a peer and print its verified identity
  version             print the version

Global flags:
  --data-dir <path>   data root (overrides RAA_DATA_DIR and the XDG default)
  --instance <name>   named instance (default: "default")
`

func run(args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("raa", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }

	var (
		dataDir  = global.String("data-dir", "", "data root")
		instance = global.String("instance", paths.DefaultInstance, "instance name")
	)
	if err := global.Parse(args); err != nil {
		return 2
	}
	rest := global.Args()
	if len(rest) == 0 {
		global.Usage()
		return 2
	}

	cmd, cmdArgs := rest[0], rest[1:]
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
	case "serve":
		return cmdServe(layout, cmdArgs, stdout, stderr)
	case "dial":
		return cmdDial(layout, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "raa: unknown command %q\n\n", cmd)
		global.Usage()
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
	fmt.Fprintf(stdout, "instance:   %s\n", layout.Instance)
	fmt.Fprintf(stdout, "node_id:    %s\n", id.ID)
	fmt.Fprintf(stdout, "public key: %x\n", id.Public)
	fmt.Fprintf(stdout, "data root:  %s\n", layout.DataRoot)
	return 0
}

func cmdServe(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "0.0.0.0:7420", "QUIC listen address")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	id, lock, err := loadForRun(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer lock.Close()

	srv, err := transport.Listen(*listen, id)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer srv.Close()
	srv.OnReject = func(err error) {
		// Peer-supplied detail stays at debug level; the message here is
		// already opaque.
		fmt.Fprintf(stderr, "rejected a connection: %v\n", err)
	}

	fmt.Fprintf(stdout, "node_id:  %s\n", id.ID)
	fmt.Fprintf(stdout, "listening on %s\n", srv.Addr())

	for {
		conn, err := srv.Accept(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return 0
			}
			fmt.Fprintf(stderr, "raa: accept: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "peer %s from %s\n", conn.Peer.NodeID, conn.RemoteAddr())
		// The connection is kept open so the peer can follow up with a
		// stream; closing it here would make the report a lie.
		go func() {
			<-ctx.Done()
			conn.Close()
		}()
	}
}

func cmdDial(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dial", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "peer address, host:port")
	timeout := fs.Duration("timeout", 10*time.Second, "handshake timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *addr == "" {
		fmt.Fprintln(stderr, "raa: dial requires --addr")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	id, err := identity.Load(layout.DataRoot)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		fmt.Fprintf(stderr, "hint: run `raa init` first\n")
		return 1
	}

	conn, err := transport.Dial(ctx, *addr, id)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer conn.Close()

	fmt.Fprintf(stdout, "connected to %s at %s\n", conn.Peer.NodeID, conn.RemoteAddr())
	return 0
}

// loadForRun takes the instance lock and loads the identity, keeping the lock
// held for the lifetime of the process: one identity must never run twice.
func loadForRun(layout paths.Layout) (*identity.Identity, *lockfile.Lock, error) {
	if err := paths.EnsureLayout(layout); err != nil {
		return nil, nil, err
	}
	lock, err := lockfile.Acquire(layout.LockFile)
	if err != nil {
		return nil, nil, err
	}
	id, err := identity.Load(layout.DataRoot)
	if err != nil {
		lock.Close()
		return nil, nil, fmt.Errorf("%w\nhint: run `raa init` first", err)
	}
	return id, lock, nil
}
