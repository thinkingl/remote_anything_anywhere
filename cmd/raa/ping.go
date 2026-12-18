package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/nettest"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
)

// cmdPing measures the path to a peer.
//
// The console's REST API is the primary interface: it runs inside the node
// that holds the identity and the live links, so it works while the node is
// serving and is reachable from a browser. This command uses that API when a
// daemon is running and falls back to an in-process run otherwise.
func cmdPing(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ping", flag.ContinueOnError)
	fs.SetOutput(stderr)
	peer := fs.String("peer", "", "target node id (via the relay when --via is set)")
	via := fs.String("via", "", "relay address")
	addr := fs.String("addr", "", "direct address of the target")
	executor := fs.String("executor", "", "node id that performs the test (default: this node)")
	mode := fs.String("transport", "auto", "quic, tcp or auto (direct only)")
	interval := fs.Duration("interval", 500*time.Millisecond, "time between probes")
	timeout := fs.Duration("timeout", 2*time.Second, "how long to wait for a reply")
	duration := fs.Duration("duration", 60*time.Second, "how long to probe")
	count := fs.Int("count", 0, "stop after this many probes (0 = by duration)")
	asJSON := fs.Bool("json", false, "print results as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *peer == "" && *addr == "" {
		fmt.Fprintln(stderr, "raa: ping requires --peer (with --via) or --addr")
		return 2
	}
	var target identity.NodeID
	if *peer != "" {
		var err error
		target, err = identity.ParseNodeID(*peer)
		if err != nil {
			fmt.Fprintf(stderr, "raa: %v\n", err)
			return 2
		}
	}

	// Prefer the running node's API: it has the identity and does not need the
	// instance lock this command would otherwise take.
	if base, token, err := consoleEndpoint(layout); err == nil {
		return pingViaAPI(base, token, map[string]any{
			"peer": *peer, "via": *via, "addr": *addr, "executor": *executor,
			"interval_ms": int(interval.Milliseconds()), "timeout_ms": int(timeout.Milliseconds()),
			"duration_s": int(duration.Seconds()), "count": *count,
		}, *asJSON, stdout, stderr)
	}

	if *executor != "" {
		fmt.Fprintln(stderr, "raa: --executor needs a running node (start `raa serve` first)")
		return 1
	}
	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	dial := func(ctx context.Context) (transport.Link, error) {
		dctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		if *via != "" {
			return transport.DialRelay(dctx, *via, n.ID, target)
		}
		return transport.DialWithRetryMode(dctx, *addr, n.ID, transport.Mode(*mode), 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *duration+10*time.Second)
	defer cancel()
	res := nettest.Run(ctx, nettest.Options{Interval: *interval, Timeout: *timeout, Duration: *duration, Count: *count}, dial)
	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(res)
		return 0
	}
	printPingResult(stdout, res)
	return 0
}

// pingViaAPI starts a run on the node and polls until it finishes.
func pingViaAPI(base, token string, body map[string]any, asJSON bool, stdout, stderr io.Writer) int {
	payload, _ := json.Marshal(body)
	status, resp, err := consolePost(base+"/api/v1/net/ping", token, string(payload))
	if err != nil || status != 202 {
		fmt.Fprintf(stderr, "raa: start ping failed: %v %v\n", err, resp)
		return 1
	}
	id, _ := resp["id"].(string)
	if id == "" {
		fmt.Fprintln(stderr, "raa: start ping returned no id")
		return 1
	}
	for {
		status, resp, err := consoleGet(base+"/api/v1/net/ping/"+id, token)
		if err != nil || status != 200 {
			fmt.Fprintf(stderr, "raa: ping status failed: %v %v\n", err, resp)
			return 1
		}
		if resp["state"] == "done" {
			raw, _ := json.Marshal(resp["result"])
			var res nettest.Result
			_ = json.Unmarshal(raw, &res)
			if asJSON {
				_, _ = stdout.Write(append(raw, '\n'))
				return 0
			}
			printPingResult(stdout, res)
			return 0
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func printPingResult(w io.Writer, res nettest.Result) {
	fmt.Fprintf(w, "sent %d, received %d, lost %d (%.1f%%): link-fail %d, timeout %d, bad %d\n",
		res.Sent, res.Received, res.Sent-res.Received, res.Loss, res.LinkFail, res.Timeout, res.Bad)
	fmt.Fprintf(w, "reconnects %d\n", res.Reconnects)
	if res.Received > 0 {
		fmt.Fprintf(w, "rtt min %s avg %s p50 %s p95 %s max %s\n",
			res.Min, res.Avg, res.P50, res.P95, res.Max)
	}
	if len(res.Outages) == 0 {
		fmt.Fprintln(w, "outages: none")
	} else {
		fmt.Fprintln(w, "outages (>= 2 intervals):")
		var lines []string
		for _, o := range res.Outages {
			lines = append(lines, fmt.Sprintf("  %s → %s  (%s, %d probes, %s)",
				o.From.Local().Format("15:04:05.000"), o.To.Local().Format("15:04:05.000"),
				o.Duration.Round(time.Millisecond), o.Probes, o.Kind))
		}
		fmt.Fprintln(w, strings.Join(lines, "\n"))
	}
	// Per-second loss buckets.
	buckets := map[int64][2]int{}
	for _, p := range res.Probes {
		sec := p.At.Unix()
		b := buckets[sec]
		b[0]++
		if p.OK {
			b[1]++
		}
		buckets[sec] = b
	}
	var secs []int64
	for s := range buckets {
		secs = append(secs, s)
	}
	for i := 0; i < len(secs); i++ {
		for j := i + 1; j < len(secs); j++ {
			if secs[j] < secs[i] {
				secs[i], secs[j] = secs[j], secs[i]
			}
		}
	}
	fmt.Fprintln(w, "per-second loss (only seconds with loss):")
	any := false
	for _, s := range secs {
		b := buckets[s]
		if b[0] == b[1] {
			continue
		}
		any = true
		fmt.Fprintf(w, "  %s  %d/%d lost\n", time.Unix(s, 0).Format("15:04:05"), b[0]-b[1], b[0])
	}
	if !any {
		fmt.Fprintln(w, "  none")
	}
}
