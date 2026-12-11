// Command raa is a node of the Remote Anything Anywhere network.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/pairing"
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
  invite [--listen]   mint a pairing invite and wait for one joiner
  pair --code <code>  join using an invite and compare the confirmation code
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
	case "invite":
		return cmdInvite(layout, cmdArgs, stdout, stderr)
	case "pair":
		return cmdPair(layout, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "raa: unknown command %q\n\n", cmd)
		global.Usage()
		return 2
	}
}

func cmdInit(layout paths.Layout, stdout, stderr io.Writer) int {
	n, err := node.Open(layout, node.Options{CreateIdentity: true})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	fmt.Fprintf(stdout, "node_id:    %s\n", n.ID.ID)
	fmt.Fprintf(stdout, "cluster_id: %s\n", n.ClusterID)
	fmt.Fprintf(stdout, "data root:  %s\n", layout.DataRoot)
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

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	srv, err := transport.Listen(*listen, n.ID)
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

	fmt.Fprintf(stdout, "node_id:  %s\n", n.ID.ID)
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
		if err := n.Audit(conn.Peer.NodeID.Raw(), n.ID.ID.Raw(), "peer.connect", "ok", `{"addr":"`+conn.RemoteAddr().String()+`"}`); err != nil {
			fmt.Fprintf(stderr, "raa: audit: %v\n", err)
		}
		// The connection is kept open so the peer can follow up with a
		// stream; closing it here would make the report a lie.
		go func() {
			<-ctx.Done()
			conn.Close()
		}()
	}
}

func cmdInvite(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "127.0.0.1:7421", "address to listen on while waiting")
	advertise := fs.String("advertise", "", "address to put in the invite (needed when listening on 0.0.0.0)")
	ttl := fs.Duration("ttl", 30*time.Minute, "how long the invite stays valid")
	kind := fs.String("kind", "friend", "relationship to offer: friend or cluster")
	yes := fs.Bool("yes", false, "accept without prompting (for scripting)")
	codeOut := fs.String("code-out", "", "write the invite code to this file instead of only printing it")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	srv, err := transport.Listen(*listen, n.ID)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer srv.Close()

	addr := *advertise
	if addr == "" {
		host, port, splitErr := net.SplitHostPort(srv.Addr().String())
		if splitErr != nil || host == "0.0.0.0" || host == "::" {
			fmt.Fprintf(stderr, "raa: listening on %s is not reachable by peers; pass --advertise <host:port>\n", srv.Addr())
			return 2
		}
		addr = net.JoinHostPort(host, port)
	}

	inv, err := pairing.NewInvite(n.ID, []string{addr}, pairing.Kind(*kind), n.ClusterID, *ttl, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	code, err := inv.String()
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	if *codeOut != "" {
		if err := os.WriteFile(*codeOut, []byte(code), 0o600); err != nil {
			fmt.Fprintf(stderr, "raa: write invite code: %v\n", err)
			return 1
		}
	}

	fmt.Fprintf(stdout, "node_id:  %s\n", n.ID.ID)
	fmt.Fprintf(stdout, "invite (%s, expires %s):\n\n%s\n\n",
		inv.Kind, inv.ExpiresAt.Format(time.RFC3339), indent(code))
	fmt.Fprintln(stdout, "waiting for the other side...")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	confirm := promptConfirm(stdout, stderr)
	if *yes {
		confirm = func(string) (bool, error) { return true, nil }
	}
	res, err := pairing.Accept(ctx, pairing.Config{
		ID:      n.ID,
		Store:   n.Store,
		Confirm: confirm,
	}, srv, inv)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\npaired with %s (%s)\n", res.Peer.NodeID, res.Peer.Relation)
	return 0
}

func cmdPair(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	code := fs.String("code", "", "invite code (omit to read it from stdin)")
	yes := fs.Bool("yes", false, "accept without prompting (for scripting)")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	text := *code
	if text == "" {
		fmt.Fprintln(stdout, "paste the invite code, then press enter:")
		line, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
		if readErr != nil && line == "" {
			fmt.Fprintf(stderr, "raa: read invite: %v\n", readErr)
			return 1
		}
		text = line
	}

	confirm := promptConfirm(stdout, stderr)
	if *yes {
		confirm = func(string) (bool, error) { return true, nil }
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	res, err := pairing.Join(ctx, pairing.Config{ID: n.ID, Store: n.Store, Confirm: confirm}, text)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\npaired with %s (%s)\n", res.Peer.NodeID, res.Peer.Relation)
	return 0
}

// promptConfirm shows the pairing code and asks a human whether it matches.
//
// The default is "no" on purpose: a stray Enter must never accept a pairing.
func promptConfirm(stdout, stderr io.Writer) func(string) (bool, error) {
	return func(sas string) (bool, error) {
		fmt.Fprintf(stdout, "\n  confirmation code:  %s\n", sas)
		fmt.Fprint(stdout, "  does the other device show the same code? [y/N] ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return false, fmt.Errorf("read confirmation: %w", err)
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		return answer == "y" || answer == "yes", nil
	}
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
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

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	conn, err := transport.Dial(ctx, *addr, n.ID)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer conn.Close()

	fmt.Fprintf(stdout, "connected to %s at %s\n", conn.Peer.NodeID, conn.RemoteAddr())
	return 0
}
