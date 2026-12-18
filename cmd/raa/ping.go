package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

type probe struct {
	seq  int64
	at   time.Time
	rtt  time.Duration
	ok   bool
	kind string // "", "link", "timeout", "bad"
	err  string
}

// cmdPing measures the path to a peer and separates two very different
// failures: occasional loss and contiguous blackouts. A network that drops one
// packet every twenty looks nothing like one that vanishes for three seconds
// every minute, and the fix differs.
func cmdPing(layout paths.Layout, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ping", flag.ContinueOnError)
	fs.SetOutput(stderr)
	peer := fs.String("peer", "", "target node id (via the relay when --via is set)")
	via := fs.String("via", "", "relay address")
	addr := fs.String("addr", "", "direct address of the target")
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

	var link transport.Link
	reconnects := 0
	var results []probe
	start := time.Now()

	for i := 0; ; i++ {
		if *count > 0 && i >= *count {
			break
		}
		if time.Since(start) >= *duration {
			break
		}
		wait := time.Until(start.Add(time.Duration(i) * *interval))
		if wait > 0 {
			time.Sleep(wait)
		}

		seq := int64(i + 1)
		at := time.Now()
		if link == nil {
			l, derr := dial(ctx)
			if derr != nil {
				results = append(results, probe{seq: seq, at: at, kind: "link", err: derr.Error()})
				continue
			}
			link = l
			reconnects++
		}
		stream, serr := link.OpenStream(ctx)
		if serr != nil {
			link.Close()
			link = nil
			results = append(results, probe{seq: seq, at: at, kind: "link", err: serr.Error()})
			continue
		}
		_ = stream.SetDeadline(time.Now().Add(*timeout))
		sent := time.Now().UnixNano()
		wErr := wire.WriteFrame(stream, &raav1.StreamOpen{
			Kind: &raav1.StreamOpen_Ping{Ping: &raav1.Ping{Seq: seq, SentNs: sent}},
		})
		if wErr != nil {
			stream.Close()
			link.Close()
			link = nil
			results = append(results, probe{seq: seq, at: at, kind: "link", err: wErr.Error()})
			continue
		}
		var pong raav1.Pong
		rErr := wire.ReadFrame(stream, &pong)
		stream.Close()
		if rErr != nil {
			results = append(results, probe{seq: seq, at: at, kind: "timeout", err: rErr.Error()})
			continue
		}
		if pong.GetSeq() != seq {
			results = append(results, probe{seq: seq, at: at, kind: "bad", err: "sequence mismatch"})
			continue
		}
		results = append(results, probe{seq: seq, at: at, rtt: time.Since(at), ok: true})
	}
	if link != nil {
		link.Close()
	}

	if len(results) == 0 {
		fmt.Fprintln(stderr, "raa: no probes were sent")
		return 1
	}

	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(map[string]any{
			"target": target.Raw(), "via": *via, "addr": *addr,
			"probes": results, "reconnects": reconnects,
		})
		return 0
	}

	printPingReport(stdout, results, reconnects, *interval)
	return 0
}

func printPingReport(w io.Writer, results []probe, reconnects int, interval time.Duration) {
	var rtts []time.Duration
	sent, recv, linkFail, timeoutFail, bad := 0, 0, 0, 0, 0
	for _, r := range results {
		sent++
		switch {
		case r.ok:
			recv++
			rtts = append(rtts, r.rtt)
		case r.kind == "link":
			linkFail++
		case r.kind == "timeout":
			timeoutFail++
		default:
			bad++
		}
	}
	fmt.Fprintf(w, "sent %d, received %d, lost %d (%.1f%%): link-fail %d, timeout %d, bad %d\n",
		sent, recv, sent-recv, pct(sent-recv, sent), linkFail, timeoutFail, bad)
	fmt.Fprintf(w, "reconnects %d\n", reconnects)
	if len(rtts) > 0 {
		sort.Slice(rtts, func(i, j int) bool { return rtts[i] < rtts[j] })
		var sum time.Duration
		for _, d := range rtts {
			sum += d
		}
		fmt.Fprintf(w, "rtt min %s avg %s p50 %s p95 %s max %s\n",
			rtts[0], sum/time.Duration(len(rtts)), rtts[len(rtts)/2], rtts[len(rtts)*95/100], rtts[len(rtts)-1])
	}

	// Outage windows: contiguous failures, with their kind mix. Anything under
	// two probe intervals is just ordinary loss, not a blackout.
	var outages []string
	minGap := interval * 2
	runStart := -1
	runLink, runTimeout := 0, 0
	flush := func(end int) {
		if runStart < 0 {
			return
		}
		from := results[runStart].at
		to := results[end].at
		if to.Sub(from) < minGap {
			runStart = -1
			runLink, runTimeout = 0, 0
			return
		}
		kind := "loss"
		if runLink > runTimeout {
			kind = "link"
		}
		outages = append(outages, fmt.Sprintf("  %s → %s  (%s, %d probes, %s)",
			from.Format("15:04:05.000"), to.Format("15:04:05.000"), to.Sub(from).Round(time.Millisecond), end-runStart, kind))
		runStart = -1
		runLink, runTimeout = 0, 0
	}
	for i, r := range results {
		if r.ok {
			flush(i - 1)
			continue
		}
		if runStart < 0 {
			runStart = i
		}
		if r.kind == "link" {
			runLink++
		} else {
			runTimeout++
		}
	}
	flush(len(results) - 1)

	if len(outages) == 0 {
		fmt.Fprintln(w, "outages: none")
	} else {
		fmt.Fprintln(w, "outages (>= 2 intervals):")
		fmt.Fprintln(w, strings.Join(outages, "\n"))
	}

	// Seconds with failures, so the shape of the loss is visible without a
	// full timeline of healthy seconds.
	buckets := map[int64][2]int{}
	for _, r := range results {
		sec := r.at.Unix()
		b := buckets[sec]
		b[0]++
		if r.ok {
			b[1]++
		}
		buckets[sec] = b
	}
	var secs []int64
	for s := range buckets {
		secs = append(secs, s)
	}
	sort.Slice(secs, func(i, j int) bool { return secs[i] < secs[j] })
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

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) * 100 / float64(b)
}
