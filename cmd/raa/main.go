// Command raa is a node of the Remote Anything Anywhere network.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/agent"
	"github.com/thinkingl/remote_anything_anywhere/internal/clusterinfo"
	"github.com/thinkingl/remote_anything_anywhere/internal/config"
	"github.com/thinkingl/remote_anything_anywhere/internal/console"
	"github.com/thinkingl/remote_anything_anywhere/internal/diag"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/jobs"
	"github.com/thinkingl/remote_anything_anywhere/internal/names"
	"github.com/thinkingl/remote_anything_anywhere/internal/nettest"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/pairing"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/peeraddrs"
	"github.com/thinkingl/remote_anything_anywhere/internal/peersync"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/punch"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/upgradehelper"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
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
  call --addr <addr>  invoke a resource on a peer (requires a grant, or same cluster)
  call --via <relay>  same, but falls back to a relay when the direct path fails
  sync --addr <addr>  exchange cluster membership with a peer
  punch --via <addr>  attempt a direct connection to a NATed peer
  forward --peer <id> expose a peer's tunnelled TCP port locally (e.g. SSH)
  upgrade --peer <id> push a binary to a cluster member and install it
  job [list|show|cancel]  inspect durable jobs
  diag                 print the most recent diagnostic events
  ping                 measure loss and outage windows on the path to a peer
  peers               list remembered peers
  grant --peer <id>   grant a peer access to a resource (use --revoke to remove)
  version             print the version

Global flags:
  --data-dir <path>   data root (overrides RAA_DATA_DIR and the XDG default)
  --instance <name>   named instance (default: "default")
  --config <path>     TOML config (default: $XDG_CONFIG_HOME/raa/<instance>.toml)
`

func run(args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("raa", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }

	var (
		dataDir    = global.String("data-dir", "", "data root")
		instance   = global.String("instance", paths.DefaultInstance, "instance name")
		configPath = global.String("config", "", "TOML config file")
	)
	explicit := map[string]bool{}
	global.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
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

	cfgFile := *configPath
	if cfgFile == "" {
		cfgFile = layout.ConfigFile
	}
	cfg, err := config.Load(cfgFile, *configPath != "")
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	// The flag wins, then the environment, then the file. paths.Resolve already
	// handled the first two, so only the file needs a second pass.
	if !explicit["data-dir"] && os.Getenv(paths.EnvDataDir) == "" && cfg.DataDir != "" {
		layout, err = paths.Resolve(paths.Options{DataDir: cfg.DataDir, Instance: *instance})
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
	}

	switch cmd {
	case "__upgrade-helper":
		// Hidden on purpose: this is the exit-and-restart path for an
		// unsupervised node, not something an operator runs by hand.
		fs := flag.NewFlagSet("__upgrade-helper", flag.ContinueOnError)
		fs.SetOutput(stderr)
		plan := fs.String("plan", "", "path to the restart plan")
		if err := fs.Parse(cmdArgs); err != nil {
			return 2
		}
		if err := upgradehelper.Run(*plan); err != nil {
			fmt.Fprintf(stderr, "raa: upgrade helper: %v\n", err)
			return 1
		}
		return 0
	case "init":
		return cmdInit(layout, stdout, stderr)
	case "info":
		return cmdInfo(layout, stdout, stderr)
	case "serve":
		return cmdServe(layout, cfg, cmdArgs, stdout, stderr)
	case "dial":
		return cmdDial(layout, cmdArgs, stdout, stderr)
	case "invite":
		return cmdInvite(layout, cmdArgs, stdout, stderr)
	case "pair":
		return cmdPair(layout, cmdArgs, stdout, stderr)
	case "pairing":
		return cmdPairing(layout, cmdArgs, stdout, stderr)
	case "call":
		return cmdCall(layout, cmdArgs, stdout, stderr)
	case "sync":
		return cmdSync(layout, cmdArgs, stdout, stderr)
	case "punch":
		return cmdPunch(layout, cmdArgs, stdout, stderr)
	case "forward":
		return cmdForward(layout, cmdArgs, stdout, stderr)
	case "upgrade":
		return cmdUpgrade(layout, cmdArgs, stdout, stderr)
	case "job":
		return cmdJob(layout, cmdArgs, stdout, stderr)
	case "diag":
		return cmdDiag(layout, cmdArgs, stdout, stderr)
	case "ping":
		return cmdPing(layout, cmdArgs, stdout, stderr)
	case "peers":
		return cmdPeers(layout, stdout, stderr)
	case "grant":
		return cmdGrant(layout, cmdArgs, stdout, stderr)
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
	clusterID := identity.DeriveClusterID(id.Public)
	if db, err := store.Open(layout.DBFile); err == nil {
		if stored, ok, err := db.GetState(store.StateClusterID); err == nil && ok {
			clusterID = stored
		}
		db.Close()
	}

	fmt.Fprintf(stdout, "instance:   %s\n", layout.Instance)
	fmt.Fprintf(stdout, "node_id:    %s\n", id.ID)
	fmt.Fprintf(stdout, "cluster_id: %s\n", clusterID)
	fmt.Fprintf(stdout, "public key: %x\n", id.Public)
	fmt.Fprintf(stdout, "data root:  %s\n", layout.DataRoot)
	return 0
}

func cmdServe(layout paths.Layout, cfg *config.Config, args []string, stdout, stderr io.Writer) int {
	diag.Init(layout.DataRoot)
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "", "QUIC listen address (default 0.0.0.0:7420)")
	share := fs.String("share", "", "directory to expose as the fs.list resource")
	shareID := fs.String("share-id", "files", "resource id for --share")
	shareTitle := fs.String("share-title", "Shared directory", "human title for --share")
	shareVis := fs.String("share-visibility", "granted", "who may see the resource: peers, granted or hidden")
	consoleAddr := fs.String("console", "", "local console address (default 127.0.0.1:7421)")
	relayAddr := fs.String("relay", "", "relay node address; pre-establish relayed links to known peers")
	forward := fs.String("forward", "", "local host:port to expose as a tunnel (e.g. 127.0.0.1:22)")
	forwardID := fs.String("forward-id", "ssh", "resource id for --forward")
	advertiseFlag := fs.String("advertise", "", "address(es) to put in invites, comma separated")
	unit := fs.String("unit", "", "systemd unit to restart after a remote upgrade (e.g. raa.service)")
	meshMax := fs.Int("mesh-max", 8, "keep up to this many peer links alive even when idle (0 disables)")
	meshInterval := fs.Duration("mesh-interval", 30*time.Second, "how often to try establishing idle mesh links")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *listen == "" {
		*listen = cfg.Listen
	}
	if *listen == "" {
		*listen = "0.0.0.0:7420"
	}
	if *consoleAddr == "" {
		*consoleAddr = cfg.Console
	}
	if *consoleAddr == "" {
		*consoleAddr = "127.0.0.1:7421"
	}

	// A directory named on the command line wins over the file, so a one-off
	// run does not require editing configuration.
	shares := cfg.Shares
	if *share != "" {
		shares = []config.Share{{
			ID:         *shareID,
			Path:       *share,
			Title:      *shareTitle,
			Visibility: *shareVis,
		}}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	registry := resource.NewRegistry()
	for _, s := range shares {
		vis := resource.Visibility(s.Visibility)
		title := s.Title
		if title == "" {
			title = s.ID
		}
		lister, err := resource.NewFSList(s.ID, title, s.Path, vis)
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		if err := registry.Register(lister); err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}

		// Reading is a separate resource id so a grant can allow listing
		// without allowing downloads, or the reverse.
		reader, err := resource.NewFSRead(s.ID+".read", title+" (read)", s.Path, vis)
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		if err := registry.Register(reader); err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
	}
	// A public entry is declared by hand, so it is restored from state rather
	// than from a flag: restarting must not silently drop the node's only
	// reachable address.
	if raw, ok, err := n.Store.GetState(store.StatePublicEntry); err == nil && ok && raw != "" {
		var pe struct {
			Addresses []string `json:"addresses"`
			Roles     []string `json:"roles"`
		}
		if json.Unmarshal([]byte(raw), &pe) == nil {
			if entry, err := resource.NewPublicEntry(pe.Addresses, pe.Roles); err == nil {
				_ = registry.Replace(entry)
			}
		}
	}

	if *forward != "" {
		tun, err := resource.NewTunnel(*forwardID, "Tunnel to "+*forward, *forward, resource.Visibility(*shareVis))
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		if err := registry.Register(tun); err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
	}

	// Persist what we actually serve, so grants have something to reference
	// and stale rows disappear when a share is removed.
	var records []store.ResourceRecord
	for _, m := range registry.Manifests() {
		records = append(records, store.ResourceRecord{
			ID:         m.ID,
			Kind:       m.Kind,
			Visibility: string(m.Visibility),
			Enabled:    true,
		})
	}
	if err := n.Store.SyncResources(records); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	advertise := cfg.Advertise
	if *advertiseFlag != "" {
		advertise = strings.Split(*advertiseFlag, ",")
	}
	if len(advertise) == 0 {
		host, port, splitErr := net.SplitHostPort(*listen)
		if splitErr == nil && host != "0.0.0.0" && host != "::" {
			advertise = []string{net.JoinHostPort(host, port)}
		} else {
			fmt.Fprintln(stderr, "raa: warning: set --advertise so invites carry a reachable address")
		}
	}

	pairMgr := pairing.NewManager(n.ID, n.Store, n.ClusterID)
	agg := clusterinfo.New(n.ID, n.Store, registry, *relayAddr)
	agg.Version = version
	agg.Addrs = advertise
	ag := &agent.Agent{
		Node: n, Registry: registry, Pairing: pairMgr, Collector: agg,
		Version: version, DataDir: layout.DataRoot, Unit: *unit, Addrs: advertise,
	}

	quicSrv, err := transport.Listen(*listen, n.ID)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer quicSrv.Close()
	quicSrv.OnReject = func(err error) {
		// Peer-supplied detail stays at debug level; the message here is
		// already opaque.
		fmt.Fprintf(stderr, "rejected a connection: %v\n", err)
	}

	// The same address and port on TCP: networks that drop UDP can still reach
	// this node. Both listeners share the port number, not the protocol.
	tcpSrv, err := transport.ListenTCP(*listen, n.ID)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer tcpSrv.Close()
	tcpSrv.OnReject = quicSrv.OnReject

	token, err := console.LoadOrCreateToken(layout.ConsoleTokenFile)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	consoleSrv, err := console.Listen(console.Config{
		Node:      n,
		Registry:  registry,
		Version:   version,
		Token:     token,
		Pairing:   pairMgr,
		Cluster:   agg,
		DataDir:   layout.DataRoot,
		Ping:      &nettest.Runner{},
		SelfLinks: ag.LinksSnapshot,
		Advertise: advertise,
	}, *consoleAddr)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer consoleSrv.Close()
	go func() {
		if err := consoleSrv.Serve(); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "raa: console: %v\n", err)
		}
	}()

	if err := writeEndpoint(layout, n, quicSrv.Addr().String(), consoleSrv.Addr().String(), stdout, stderr); err != nil {
		return 1
	}

	fmt.Fprintf(stdout, "node_id:  %s\n", n.ID.ID)
	fmt.Fprintf(stdout, "listening on %s (quic + tcp)\n", quicSrv.Addr())
	fmt.Fprintf(stdout, "console:  http://%s\n", consoleSrv.Addr())

	go pushInfoLoop(ctx, n, registry, agg)

	// A cluster should stay connected while idle. The mesh keeps a few peer
	// links established even with no traffic, so a later request does not have
	// to pay for a fresh handshake -- and so a node learns whether it can reach
	// its peers before it needs them.
	go meshLoop(ctx, n, ag, *relayAddr, *meshMax, *meshInterval)

	// Refresh the cluster view in the background. Names and membership travel
	// with the info exchange, and the exchange only runs when something asks
	// for a view -- so without this a node learns a rename only when somebody
	// opens its console.
	go refreshLoop(ctx, agg)
	if *relayAddr != "" {
		// Keep one connection to the relay and keep serving it. The relay can
		// open streams on it, which is how it reaches a node behind NAT.
		go keepLinkToRelay(ctx, n, ag, *relayAddr, stderr)
	}

	// Durable jobs: the plan lives in the database, so a restart in the middle
	// of one (including a self-upgrade) resumes instead of losing the work.
	worker := &jobs.Worker{
		ID: n.ID, Store: n.Store, Version: version, DataDir: layout.DataRoot, Unit: *unit,
		Links: ag.Candidates,
	}
	go worker.Run(ctx)

	if *relayAddr != "" {
		peers, err := n.Store.ListPeers()
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		// Only the higher node id listens; the lower one dials. A lower-id
		// node that pre-opened would dial with no partner, time out after the
		// handshake deadline, and leave a dead stream in the relay's table --
		// which the next request from the same node would pair with.
		for _, p := range peers {
			// The relay cannot relay to itself, so a waiting stream for it
			// can never be paired; skip it instead of logging a failure.
			if isRelay(n.Store, p, *relayAddr) {
				continue
			}
			// Both sides pre-open. Which side dials the inner QUIC is fixed
			// by node id, so that same side must also be the one holding a
			// waiting stream -- restricting pre-opening to the higher id made
			// every request from the higher id wait for a partner that was
			// never posted.
			go relayLoop(ctx, n, ag, *relayAddr, p.NodeID, stdout, stderr)
		}
		fmt.Fprintf(stdout, "relay:  %s (%d peers)\n", *relayAddr, len(peers))
	}

	serveLinks(ctx, quicSrv, n, ag, stdout, stderr)
	serveLinks(ctx, tcpSrv, n, ag, stdout, stderr)

	// Both accept loops run in the background; the process must stay alive
	// until a signal arrives, or the listeners vanish immediately.
	<-ctx.Done()
	return 0
}

// pushInfoLoop reports this node's manifest to the relay, so members that the
// relay cannot dial still show up in its cluster view.
func pushInfoLoop(ctx context.Context, n *node.Node, registry *resource.Registry, agg *clusterinfo.Aggregator) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		addr := agg.RelayAddr()
		if addr == "" {
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		link, err := transport.Dial(dctx, addr, n.ID)
		if err != nil {
			if os.Getenv("RAA_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "push: dial %s: %v\n", addr, err)
			}
			cancel()
			continue
		}
		nm := names.Load(n.Store)
		push := &raav1.InfoPush{
			NodeId: n.ID.ID.Raw(), NodeName: nm.Node,
			ClusterName: nm.Cluster, ClusterNameAt: nm.ClusterAt,
			Version: version, Goos: runtime.GOOS, Goarch: runtime.GOARCH, Addrs: agg.Addrs,
		}
		for _, m := range registry.Manifests() {
			push.Resources = append(push.Resources, &raav1.InfoResource{
				Id: m.ID, Kind: m.Kind, Title: m.Title,
				Visibility: string(m.Visibility), Operations: m.Operations, Params: m.Params,
			})
		}
		if os.Getenv("RAA_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "push: sending to %s (%d resources)\n", addr, len(registry.Manifests()))
		}
		if stream, err := link.OpenStream(dctx); err == nil {
			_ = stream.SetDeadline(time.Now().Add(2 * time.Second))
			if err := wire.WriteFrame(stream, &raav1.StreamOpen{
				Kind: &raav1.StreamOpen_Push{Push: push},
			}); err == nil {
				// Wait for the acknowledgement: closing the connection with
				// the frame still in flight drops it.
				var ack raav1.InfoReply
				_ = wire.ReadFrame(stream, &ack)
			}
			_ = stream.Close()
		}
		link.Close()
		cancel()
	}
}

// markControlStream opens the stream that labels this connection as the node's
// persistent channel, and keeps it open for the connection's lifetime.
func markControlStream(ctx context.Context, n *node.Node, link transport.Link, stderr io.Writer) {
	stream, err := link.OpenStream(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "raa: control stream: %v\n", err)
		return
	}
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Control{Control: &raav1.ControlOpen{NodeId: n.ID.ID.Raw()}},
	}); err != nil {
		stream.Close()
		return
	}
	go func() {
		// Hold it: the marking must last exactly as long as the channel.
		<-ctx.Done()
		stream.Close()
	}()
}

// refreshLoop keeps the cluster view warm so names and membership propagate
// without waiting for a visitor.
func refreshLoop(ctx context.Context, agg *clusterinfo.Aggregator) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			agg.Snapshot(ctx)
		}
	}
}

// syncMembership keeps the node's view of the cluster current over the
// connection it already holds to the relay. Without it a node that joined
// after this one is never learned, and relay streams can never be opened for
// it.
func syncMembership(ctx context.Context, n *node.Node, link transport.Link) {
	for {
		_ = peersync.Exchange(ctx, link, n.Store, n.ClusterID, n.ID.ID)
		select {
		case <-ctx.Done():
			return
		case <-time.After(60 * time.Second):
		}
	}
}

// isRelay reports whether a peer is the relay this node pre-opens through:
// a waiting stream aimed at the relay itself can never be paired.
func isRelay(st *store.Store, p store.Peer, relayAddr string) bool {
	if relayAddr == "" {
		return false
	}
	if p.LastAddr == relayAddr {
		return true
	}
	for _, a := range peeraddrs.Load(st, p.NodeID) {
		if a == relayAddr {
			return true
		}
	}
	return false
}

// meshLoop keeps up to max peer connections alive by dialling peers the node
// is not currently connected to, from addresses it has learned.
func meshLoop(ctx context.Context, n *node.Node, ag *agent.Agent, relay string, max int, interval time.Duration) {
	if max <= 0 || interval <= 0 {
		return
	}
	var inflight sync.Map
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if ag.Links() >= max {
			continue
		}
		peers, err := n.Store.ListPeers()
		if err != nil {
			continue
		}
		for _, p := range peers {
			if p.NodeID == n.ID.ID || ag.OpenTo(p.NodeID) != nil {
				continue
			}
			if ag.Links() >= max {
				break
			}
			if _, busy := inflight.LoadOrStore(p.NodeID.Raw(), struct{}{}); busy {
				continue
			}
			go func(p store.Peer) {
				defer inflight.Delete(p.NodeID.Raw())
				link, ok := dialMesh(ctx, n, p, relay)
				if !ok {
					return
				}
				ag.HandleLink(ctx, link)
				link.Close()
			}(p)
		}
	}
}

// dialMesh tries remembered addresses first, then the relay.
func dialMesh(ctx context.Context, n *node.Node, p store.Peer, relay string) (transport.Link, bool) {
	addrs := peeraddrs.Load(n.Store, p.NodeID)
	if p.LastAddr != "" {
		addrs = append(addrs, p.LastAddr)
	}
	for _, addr := range addrs {
		dctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		link, err := transport.DialWithRetryMode(dctx, addr, n.ID, transport.ModeAuto, 1)
		cancel()
		if err == nil {
			diag.Add("mesh", p.NodeID.Raw(), "connected via "+addr, nil)
			return link, true
		}
		diag.Add("mesh", p.NodeID.Raw(), "dial "+addr, err)
	}
	if relay != "" {
		link, err := transport.DialRelay(ctx, relay, n.ID, p.NodeID)
		if err == nil {
			diag.Add("mesh", p.NodeID.Raw(), "connected via relay", nil)
			return link, true
		}
		diag.Add("mesh", p.NodeID.Raw(), "relay", err)
	}
	return nil, false
}

// keepLinkToRelay holds one connection to the relay and serves the streams it
// opens. The connection direction is ours; the traffic is not.
func keepLinkToRelay(ctx context.Context, n *node.Node, ag *agent.Agent, addr string, stderr io.Writer) {
	for ctx.Err() == nil {
		link, err := transport.Dial(ctx, addr, n.ID)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		// The address that worked is worth remembering: a relay reached by a
		// different name than its peer record holds (LAN vs public) is
		// otherwise dialled at the stale one by every later fetch.
		peeraddrs.Remember(n.Store, link.PeerInfo().NodeID, []string{addr})
		// Declare this connection as the node's persistent channel before
		// serving it: the relay then knows which link to prefer.
		markControlStream(ctx, n, link, stderr)
		go syncMembership(ctx, n, link)
		ag.HandleLink(ctx, link)
		link.Close()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// relayLoop keeps a relayed link to one peer alive.
//
// Both sides of a relayed connection must open a stream to the relay, so a
// serving node pre-establishes one per known peer and serves resources on it
// exactly as it would on a direct connection.
func relayLoop(ctx context.Context, n *node.Node, ag *agent.Agent, relayAddr string, peer identity.NodeID, stdout, stderr io.Writer) {
	// Several waiting streams per peer. One was not enough: an established
	// link used to take it, and a burst of requests paired with nothing and
	// timed out after PairWait. A small pool means a request finds a waiting
	// stream even while others are in use.
	const waiters = 4
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var lastLog time.Time
			for ctx.Err() == nil {
				link, err := transport.DialRelayWaiting(ctx, relayAddr, n.ID, peer)
				if err != nil {
					if ctx.Err() == nil {
						diag.Add("relay", peer.Raw(), "dial failed", err)
						if time.Since(lastLog) > 30*time.Second {
							fmt.Fprintf(stderr, "raa: relay to %s: %v\n", peer, err)
							lastLog = time.Now()
						}
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
					}
					continue
				}
				go ag.HandleLink(ctx, link)
				diag.Add("relay", peer.Raw(), "linked", nil)
				// Immediately go back to waiting for the next partner.
			}
		}()
	}
	wg.Wait()
}

// acceptor is shared by the QUIC and TCP servers.
type acceptor interface {
	Accept(ctx context.Context) (transport.Link, error)
}

// serveLinks runs one accept loop in the background.
func serveLinks(ctx context.Context, srv acceptor, n *node.Node, ag *agent.Agent, stdout, stderr io.Writer) {
	go func() {
		for {
			conn, err := srv.Accept(ctx)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, context.Canceled) {
					return
				}
				fmt.Fprintf(stderr, "raa: accept: %v\n", err)
				continue
			}
			fmt.Fprintf(stdout, "peer %s from %s (%s)\n", conn.PeerInfo().NodeID, conn.RemoteAddr(), conn.Mode())
			_ = n.Audit(conn.PeerInfo().NodeID.Raw(), n.ID.ID.Raw(), "peer.connect", "ok",
				`{"addr":"`+conn.RemoteAddr().String()+`","transport":"`+conn.Mode()+`"}`)
			go ag.HandleLink(ctx, conn)
		}
	}()
}

func cmdInvite(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kind := fs.String("kind", "cluster", "relationship to offer: friend or cluster")
	ttl := fs.Duration("ttl", 30*time.Minute, "how long the invite stays valid")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	base, token, err := consoleEndpoint(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	body := fmt.Sprintf(`{"kind":%q,"ttl_seconds":%d}`, *kind, int64(ttl.Seconds()))
	status, resp, err := consolePost(base+"/api/v1/pairing/invites", token, body)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	if status != http.StatusCreated {
		fmt.Fprintf(stderr, "raa: invite failed: %v\n", resp)
		return 1
	}
	code, _ := resp["code"].(string)
	fmt.Fprintf(stdout, "invite (%s, expires %v):\n\n%s\n", *kind, resp["expires_at"], code)
	fmt.Fprintln(stdout, "\nthe joining node runs: raa pair --code <code>")
	fmt.Fprintln(stdout, "then confirm here with: raa pairing list / raa pairing confirm <id> --code <code shown by joiner>")
	return 0
}

func cmdPairing(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: raa pairing list | confirm <id> --code <code> | reject <id>")
		return 2
	}
	base, token, err := consoleEndpoint(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	switch args[0] {
	case "list":
		status, resp, err := consoleGet(base+"/api/v1/pairing/pending", token)
		if err != nil || status != http.StatusOK {
			fmt.Fprintf(stderr, "raa: %v %v\n", err, resp)
			return 1
		}
		list, _ := resp["pending"].([]any)
		if len(list) == 0 {
			fmt.Fprintln(stdout, "no pending pairings")
			return 0
		}
		for _, item := range list {
			m, _ := item.(map[string]any)
			fmt.Fprintf(stdout, "%v  peer=%v  code=%v  kind=%v\n", m["id"], m["peer_id"], m["sas"], m["kind"])
		}
		return 0

	case "confirm":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: raa pairing confirm <id> --code 6WC-AP9")
			return 2
		}
		// The id comes first, so it must be taken before flag parsing: Go's
		// flag package stops at the first non-flag argument.
		id := args[1]
		fs := flag.NewFlagSet("pairing confirm", flag.ContinueOnError)
		fs.SetOutput(stderr)
		code := fs.String("code", "", "the code shown on the joining node")
		if err := fs.Parse(args[2:]); err != nil {
			return 2
		}
		body := fmt.Sprintf(`{"code":%q}`, *code)
		status, resp, err := consolePost(base+"/api/v1/pairing/pending/"+id+"/confirm", token, body)
		if err != nil || status != http.StatusOK {
			fmt.Fprintf(stderr, "raa: confirm failed: %v %v\n", err, resp)
			return 1
		}
		fmt.Fprintln(stdout, "confirmed")
		return 0

	case "reject":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: raa pairing reject <id>")
			return 2
		}
		status, resp, err := consolePost(base+"/api/v1/pairing/pending/"+args[1]+"/reject", token, "{}")
		if err != nil || status != http.StatusOK {
			fmt.Fprintf(stderr, "raa: reject failed: %v %v\n", err, resp)
			return 1
		}
		fmt.Fprintln(stdout, "rejected")
		return 0
	}
	fmt.Fprintf(stderr, "raa: unknown pairing command %q\n", args[0])
	return 2
}

func cmdPair(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	code := fs.String("code", "", "invite code (omit to read it from stdin)")
	mode := fs.String("transport", "auto", "quic, tcp or auto")
	adv := fs.String("advertise", "", "address this node will listen on after pairing (host:port)")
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

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	// The confirmation happens on the other side: this node shows the code and
	// waits, which is why there is no prompt here.
	var advertise []string
	if *adv != "" {
		advertise = []string{*adv}
	}
	res, err := pairing.JoinVia(ctx, pairing.Config{
		ID: n.ID, Store: n.Store, Transport: transport.Mode(*mode), Advertise: advertise,
	}, text, func(sas string) {
		fmt.Fprintf(stdout, "\n  confirmation code:  %s\n", sas)
		fmt.Fprintln(stdout, "  ask the other side to enter this code, then wait...")
	})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\npaired with %s (%s)\n", res.Peer.NodeID, res.Peer.Relation)
	return 0
}

func cmdCall(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("call", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "peer address, host:port")
	id := fs.String("resource", "", "resource id")
	op := fs.String("op", "list", "operation")
	payload := fs.String("args", "", "JSON arguments")
	mode := fs.String("transport", "auto", "quic, tcp or auto")
	via := fs.String("via", "", "relay address, host:port (implies --peer)")
	peer := fs.String("peer", "", "target node id, required with --via")
	timeout := fs.Duration("timeout", 30*time.Second, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *id == "" {
		fmt.Fprintln(stderr, "raa: call requires --resource")
		return 2
	}
	if *via != "" && *peer == "" {
		fmt.Fprintln(stderr, "raa: --via requires --peer")
		return 2
	}
	if *via == "" && *addr == "" {
		fmt.Fprintln(stderr, "raa: call requires --addr or --via")
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	transportMode := transport.Mode(*mode)

	var target identity.NodeID
	if *peer != "" {
		target, err = identity.ParseNodeID(*peer)
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 2
		}
	}

	// Build the path list in preference order: direct first, relay last. The
	// caller does not have to know which one will work.
	type attempt struct {
		name string
		dial func() (transport.Link, error)
	}
	var attempts []attempt

	directAddr := *addr
	if directAddr == "" && target != "" {
		// Fall back to the last address we saw this peer at.
		if p, err := n.Store.GetPeer(target); err == nil {
			directAddr = p.LastAddr
		}
	}
	if directAddr != "" {
		address := directAddr
		attempts = append(attempts, attempt{"direct", func() (transport.Link, error) {
			return transport.DialWithRetryMode(ctx, address, n.ID, transportMode, 2)
		}})
	}
	if *via != "" {
		relayAddress := *via
		attempts = append(attempts, attempt{"relay", func() (transport.Link, error) {
			return transport.DialRelay(ctx, relayAddress, n.ID, target)
		}})
	}
	if len(attempts) == 0 {
		fmt.Fprintln(stderr, "raa: no path to the peer: pass --addr, or --via with --peer")
		return 2
	}

	// A TCP link carries a single stream, so its sync needs its own
	// connection; QUIC and relay links are multiplexed and can share one.
	shareLink := *via != "" || transportMode != transport.ModeTCP

	var (
		conn     transport.Link
		pathName string
		lastErr  error
	)
	for _, a := range attempts {
		link, err := a.dial()
		if err == nil {
			conn, pathName = link, a.name
			break
		}
		lastErr = err
		fmt.Fprintf(stderr, "raa: path %s unavailable: %v\n", a.name, err)
	}
	if conn == nil {
		fmt.Fprintf(stderr, "raa: no path to the peer: %v\n", lastErr)
		return 1
	}
	defer conn.Close()
	fmt.Fprintf(stderr, "raa: path: %s\n", pathName)

	if !shareLink {
		// The sync needs a connection of its own on a single-stream link.
		if syncLink, err := transport.DialWithRetryMode(ctx, directAddr, n.ID, transportMode, 1); err == nil {
			if err := peersync.Exchange(ctx, syncLink, n.Store, n.ClusterID, n.ID.ID); err != nil &&
				!errors.Is(err, peersync.ErrDifferentCluster) {
				fmt.Fprintf(stderr, "raa: note: cluster sync failed: %v\n", err)
			}
			syncLink.Close()
		}
	} else {
		if err := peersync.Exchange(ctx, conn, n.Store, n.ClusterID, n.ID.ID); err != nil &&
			!errors.Is(err, peersync.ErrDifferentCluster) {
			fmt.Fprintf(stderr, "raa: note: cluster sync failed: %v\n", err)
		}
	}

	stream, err := conn.OpenStream(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer stream.Close()

	open := &raav1.ResourceOpen{ResourceId: *id, Op: *op}
	if *payload != "" {
		open.Args = []byte(*payload)
	}
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Resource{Resource: open},
	}); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	var reply raav1.ResourceReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	if !reply.GetOk() {
		fmt.Fprintf(stderr, "raa: denied: %s\n", reply.GetError())
		return 1
	}

	for {
		var frame raav1.ResourceFrame
		if err := wire.ReadFrame(stream, &frame); err != nil {
			fmt.Fprintf(stderr, "raa: read body: %v\n", err)
			return 1
		}
		if frame.GetEnd() {
			if msg := frame.GetError(); msg != "" {
				fmt.Fprintf(stderr, "raa: %s\n", msg)
				return 1
			}
			return 0
		}
		if _, err := stdout.Write(frame.GetData()); err != nil {
			fmt.Fprintf(stderr, "raa: write output: %v\n", err)
			return 1
		}
	}
}

// endpointInfo is written next to the data so tools and tests can find the
// addresses actually bound, instead of guessing ports.
type endpointInfo struct {
	Instance  string `json:"instance"`
	Version   string `json:"version"`
	NodeID    string `json:"node_id"`
	ClusterID string `json:"cluster_id"`
	QUIC      string `json:"quic"`
	Console   string `json:"console"`
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

func writeEndpoint(layout paths.Layout, n *node.Node, quicAddr, consoleAddr string, stdout, stderr io.Writer) error {
	info := endpointInfo{
		Instance:  layout.Instance,
		Version:   version,
		NodeID:    n.ID.ID.Raw(),
		ClusterID: n.ClusterID,
		QUIC:      quicAddr,
		Console:   consoleAddr,
		PID:       os.Getpid(),
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	buf, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "raa: encode endpoint: %v\n", err)
		return err
	}
	if err := os.WriteFile(layout.EndpointFile, append(buf, '\n'), 0o600); err != nil {
		fmt.Fprintf(stderr, "raa: write endpoint: %v\n", err)
		return err
	}
	return nil
}

// openStoreWithoutLock opens storage for a management command that may run
// while the daemon holds the instance lock.
//
// SQLite serialises writers itself, and these commands only touch the
// database, so taking the process-wide lock would only prevent useful work.
// Once the local console exists, management will go through it instead.
func openStoreWithoutLock(layout paths.Layout) (*identity.Identity, *store.Store, error) {
	id, err := identity.Load(layout.DataRoot)
	if err != nil {
		return nil, nil, fmt.Errorf("%w\nhint: run `raa init` first", err)
	}
	db, err := store.Open(layout.DBFile)
	if err != nil {
		return nil, nil, err
	}
	return id, db, nil
}

func cmdSync(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "peer address, host:port")
	mode := fs.String("transport", "auto", "quic, tcp or auto")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *addr == "" {
		fmt.Fprintln(stderr, "raa: sync requires --addr")
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, err := transport.DialWithRetryMode(ctx, *addr, n.ID, transport.Mode(*mode), 3)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer conn.Close()

	if err := peersync.Exchange(ctx, conn, n.Store, n.ClusterID, n.ID.ID); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	peers, err := n.Store.ListPeers()
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "synced; %d peers known\n", len(peers))
	return 0
}

func cmdPeers(layout paths.Layout, stdout, stderr io.Writer) int {
	_, db, err := openStoreWithoutLock(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer db.Close()

	peers, err := db.ListPeers()
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	if len(peers) == 0 {
		fmt.Fprintln(stdout, "no peers")
		return 0
	}
	for _, p := range peers {
		label := p.Alias
		if label == "" {
			label = "-"
		}
		fmt.Fprintf(stdout, "%s  %-8s %s\n", p.NodeID, p.Relation, label)
	}
	return 0
}

func cmdGrant(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("grant", flag.ContinueOnError)
	fs.SetOutput(stderr)
	peerID := fs.String("peer", "", "peer node id")
	resourceID := fs.String("resource", "", "resource id")
	ttl := fs.Duration("ttl", 0, "grant lifetime (0 means it does not expire)")
	revoke := fs.Bool("revoke", false, "remove the grant instead of adding it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *peerID == "" || *resourceID == "" {
		fmt.Fprintln(stderr, "raa: grant requires --peer and --resource")
		return 2
	}

	id, db, err := openStoreWithoutLock(layout)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer db.Close()

	peer, err := identity.ParseNodeID(*peerID)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 2
	}
	if _, err := db.GetPeer(peer); err != nil {
		fmt.Fprintf(stderr, "raa: unknown peer %s\n", peer)
		return 1
	}

	if *revoke {
		if err := db.DeleteGrant(peer, *resourceID); err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "revoked %s -> %s\n", *resourceID, peer)
		return 0
	}

	var expires int64
	if *ttl > 0 {
		expires = time.Now().Add(*ttl).UnixMicro()
	}
	if err := db.UpsertGrant(store.Grant{
		PeerID:     peer,
		ResourceID: *resourceID,
		ExpiresAt:  expires,
		CreatedBy:  id.ID.Raw(),
	}); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	_, _ = db.AppendAudit(store.AuditEntry{
		Actor:  id.ID.Raw(),
		Target: peer.Raw(),
		Action: "grant.create",
		Result: "ok",
		Detail: fmt.Sprintf(`{"resource":%q}`, *resourceID),
	})
	fmt.Fprintf(stdout, "granted %s -> %s\n", *resourceID, peer)
	return 0
}

func cmdPunch(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("punch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	via := fs.String("via", "", "signaler address, host:port")
	peer := fs.String("peer", "", "target node id")
	listen := fs.String("listen", "0.0.0.0:0", "local UDP address to punch from")
	timeout := fs.Duration("timeout", 45*time.Second, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *via == "" || *peer == "" {
		fmt.Fprintln(stderr, "raa: punch requires --via and --peer")
		return 2
	}

	target, err := identity.ParseNodeID(*peer)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	fmt.Fprintf(stdout, "punching towards %s via %s (local %s)\n", target, *via, *listen)
	res, err := punch.Run(ctx, punch.Config{
		ID:           n.ID,
		SignalerAddr: *via,
		Target:       target,
		ListenAddr:   *listen,
		Timeout:      *timeout,
	})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer res.Link.Close()

	fmt.Fprintf(stdout, "direct path established: %s -> %s\n", res.LocalAddr, res.PeerAddr)

	if err := punch.Echo(ctx, res.Link, []byte("ping")); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "echo ok over the punched path (%s)\n", res.Link.Mode())
	return 0
}

func cmdForward(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	fs.SetOutput(stderr)
	peer := fs.String("peer", "", "target node id")
	via := fs.String("via", "", "relay address; empty means direct")
	addr := fs.String("addr", "", "direct peer address")
	local := fs.String("local", "127.0.0.1:2222", "local address to listen on")
	resourceID := fs.String("resource", "ssh", "tunnel resource id on the peer")
	mode := fs.String("transport", "auto", "quic, tcp or auto (direct only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *peer == "" {
		fmt.Fprintln(stderr, "raa: forward requires --peer")
		return 2
	}
	target, err := identity.ParseNodeID(*peer)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 2
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	ln, err := net.Listen("tcp", *local)
	if err != nil {
		fmt.Fprintf(stderr, "raa: listen %s: %v\n", *local, err)
		return 1
	}
	defer ln.Close()

	fmt.Fprintf(stdout, "forwarding %s -> peer %s resource %q\n", *local, target, *resourceID)
	fmt.Fprintf(stdout, "now run: ssh -p %s <user>@127.0.0.1\n", strings.Split(*local, ":")[len(strings.Split(*local, ":"))-1])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	diag.Init(layout.DataRoot)

	// One link per peer, reused by every local connection: the inner QUIC
	// connection multiplexes streams, so reconnecting per connection was both
	// wasteful and the reason a second concurrent forward failed.
	cache := &linkCache{dial: func(ctx context.Context) (transport.Link, error) {
		if *via != "" {
			return transport.DialRelay(ctx, *via, n.ID, target)
		}
		return transport.DialWithRetryMode(ctx, *addr, n.ID, transport.Mode(*mode), 2)
	}}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			fmt.Fprintf(stderr, "raa: accept: %v\n", err)
			continue
		}
		go func(c net.Conn) {
			defer c.Close()
			if err := forwardConn(ctx, cache, *resourceID, c); err != nil {
				fmt.Fprintf(stderr, "raa: forward: %v\n", err)
			}
		}(conn)
	}
}

// linkCache keeps one link per peer alive and hands it to every connection.
type linkCache struct {
	mu   sync.Mutex
	link transport.Link
	dial func(context.Context) (transport.Link, error)
}

// get returns the cached link, dialling one if needed.
//
// Dialling happens under the lock on purpose: two connections arriving at once
// must not each open a link, because the serving side only keeps a limited
// number of them waiting.
func (c *linkCache) get(ctx context.Context) (transport.Link, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link != nil {
		return c.link, nil
	}
	link, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	c.link = link
	return link, nil
}

// drop closes link if it is the cached one, so the next caller redials.
func (c *linkCache) drop(link transport.Link) {
	c.mu.Lock()
	if c.link == link {
		c.link = nil
	}
	c.mu.Unlock()
	link.Close()
}

// forwardConn carries one local connection over the shared link.
func forwardConn(ctx context.Context, cache *linkCache, resourceID string, c net.Conn) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		link, err := cache.get(ctx)
		if err != nil {
			return err
		}
		stream, err := link.OpenStream(ctx)
		if err != nil {
			// The cached link is dead; drop it and dial once more.
			cache.drop(link)
			lastErr = err
			continue
		}
		return proxyStream(stream, c, resourceID)
	}
	return fmt.Errorf("no usable link: %w", lastErr)
}

// proxyStream runs the tunnel handshake on stream and then copies bytes both
// ways until either side closes.
func proxyStream(stream transport.Stream, c net.Conn, resourceID string) error {
	defer stream.Close()

	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Resource{Resource: &raav1.ResourceOpen{
			ResourceId: resourceID,
			Op:         "connect",
			Raw:        true,
		}},
	}); err != nil {
		return err
	}
	var reply raav1.ResourceReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return err
	}
	if !reply.GetOk() {
		return fmt.Errorf("%s", reply.GetError())
	}

	diag.Add("forward", resourceID, "session start", nil)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(stream, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, stream); done <- struct{}{} }()
	<-done
	diag.Add("forward", resourceID, "session end", nil)
	return nil
}

func cmdDial(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dial", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "peer address, host:port")
	mode := fs.String("transport", "auto", "quic, tcp or auto")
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

	conn, err := transport.DialMode(ctx, *addr, n.ID, transport.Mode(*mode))
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer conn.Close()

	fmt.Fprintf(stdout, "connected to %s at %s (%s)\n", conn.PeerInfo().NodeID, conn.RemoteAddr(), conn.Mode())
	return 0
}

// stringList collects a repeatable flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func cmdUpgrade(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	peer := fs.String("peer", "", "target node id (must be a cluster member)")
	via := fs.String("via", "", "relay address; empty means direct")
	addr := fs.String("addr", "", "direct peer address")
	file := fs.String("file", "", "binary to install (single node)")
	version := fs.String("version", "", "version label for the audit trail")
	all := fs.Bool("cluster", false, "upgrade every reachable cluster member, one at a time")
	var artifacts stringList
	fs.Var(&artifacts, "artifact", "goos/goarch=path, repeatable (with --cluster)")
	perNode := fs.Duration("wait", 2*time.Minute, "how long to wait for a node to come back")
	follow := fs.Bool("follow", true, "follow the job until it finishes")
	timeout := fs.Duration("timeout", 15*time.Minute, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *all {
		if *version == "" || len(artifacts) == 0 {
			fmt.Fprintln(stderr, "raa: --cluster requires --version and at least one --artifact goos/goarch=path")
			return 2
		}
		return enqueueClusterUpgrade(layout, *version, artifacts, *via, int(perNode.Seconds()), *follow, *timeout, stdout, stderr)
	}
	if *peer == "" || *file == "" {
		fmt.Fprintln(stderr, "raa: upgrade requires --peer and --file, or --cluster")
		return 2
	}
	target, err := identity.ParseNodeID(*peer)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 2
	}

	payload, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintf(stderr, "raa: read artifact: %v\n", err)
		return 1
	}
	sum := sha256.Sum256(payload)

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	var link transport.Link
	if *via != "" {
		link, err = transport.DialRelay(ctx, *via, n.ID, target)
	} else {
		link, err = transport.DialWithRetryMode(ctx, *addr, n.ID, transport.ModeAuto, 2)
	}
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer link.Close()

	stream, err := link.OpenStream(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer stream.Close()

	req := &raav1.StreamOpen{Kind: &raav1.StreamOpen_Manage{Manage: &raav1.ManageRequest{
		Op: "upgrade", Version: *version, Sha256: hex.EncodeToString(sum[:]), Size: int64(len(payload)),
	}}}
	if err := wire.WriteFrame(stream, req); err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}

	const chunk = 32 << 10
	for off := 0; off < len(payload); off += chunk {
		end := off + chunk
		if end > len(payload) {
			end = len(payload)
		}
		msg := &raav1.ManageChunk{Data: payload[off:end], Last: end == len(payload)}
		if err := wire.WriteFrame(stream, msg); err != nil {
			fmt.Fprintf(stderr, "raa: send artifact: %v\n", err)
			return 1
		}
	}

	var reply raav1.ManageReply
	if err := wire.ReadFrame(stream, &reply); err != nil {
		fmt.Fprintf(stderr, "raa: read reply: %v\n", err)
		return 1
	}
	if !reply.GetOk() {
		fmt.Fprintf(stderr, "raa: upgrade refused: %s\n", reply.GetError())
		return 1
	}
	fmt.Fprintf(stdout, "upgrade accepted: %s\n", reply.GetDetail())
	return 0
}

func cmdDiag(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	n := fs.Int("n", 80, "how many recent events to print")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	entries, err := diag.ReadFile(filepath.Join(layout.DataRoot, "diag.jsonl"))
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	if len(entries) > *n {
		entries = entries[len(entries)-*n:]
	}
	for _, e := range entries {
		line := fmt.Sprintf("%s  %-8s %-16s %s", e.Time, e.Kind, e.Node, e.Detail)
		if e.Err != "" {
			line += "  err=" + e.Err
		}
		fmt.Fprintln(stdout, line)
	}
	return 0
}
