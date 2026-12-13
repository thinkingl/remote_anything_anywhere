package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// upgradeCluster upgrades cluster members one at a time.
//
// Serial by design: if an upgrade went wrong on every node at once there would
// be no working node left to fix it from. One at a time keeps a working path
// open at all times.
func upgradeCluster(layout paths.Layout, version string, artifacts stringList, via string, perNode, timeout time.Duration, stdout, stderr io.Writer) int {
	payloads := map[string][]byte{}
	for _, entry := range artifacts {
		key, path, ok := splitArtifact(entry)
		if !ok {
			fmt.Fprintf(stderr, "raa: --artifact %q is not goos/goarch=path\n", entry)
			return 2
		}
		body, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "raa: read %s: %v\n", path, err)
			return 1
		}
		payloads[key] = body
	}

	n, err := node.Open(layout, node.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	defer n.Close()

	peers, err := n.Store.ListPeers()
	if err != nil {
		fmt.Fprintf(stderr, "raa: %v\n", err)
		return 1
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].NodeID < peers[j].NodeID })

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var upgraded, skipped, failed int
	for _, p := range peers {
		if p.Relation != store.RelationCluster || p.NodeID == n.ID.ID {
			continue
		}
		status, err := upgradeOne(ctx, n, p, version, payloads, via, perNode, stdout, stderr)
		switch {
		case err != nil:
			failed++
			fmt.Fprintf(stderr, "raa: %s: %v\n", p.NodeID, err)
			fmt.Fprintf(stderr, "raa: stopping; %d upgraded, %d skipped before this failure\n", upgraded, skipped)
			return 1
		case status == "":
			skipped++
		default:
			upgraded++
			fmt.Fprintf(stdout, "%s: %s\n", p.NodeID, status)
		}
	}

	fmt.Fprintf(stdout, "\n%d upgraded, %d skipped\n", upgraded, skipped)
	fmt.Fprintln(stdout, "this node was not upgraded: a node cannot restart itself while orchestrating. Upgrade it last, from another node.")
	return 0
}

// upgradeOne returns a short status, or "" when the node was skipped.
func upgradeOne(ctx context.Context, n *node.Node, p store.Peer, version string, payloads map[string][]byte, via string, wait time.Duration, stdout, stderr io.Writer) (string, error) {
	link, err := dialPeer(ctx, n, p, via)
	if err != nil {
		// Unreachable is skipped, not fatal -- but it is reported, because a
		// silent skip looks like a node that was upgraded.
		fmt.Fprintf(stderr, "  %s: skipped, unreachable: %v\n", p.NodeID, err)
		return "", nil
	}
	info, err := fetchInfo(ctx, link)
	link.Close()
	if err != nil {
		fmt.Fprintf(stderr, "  %s: skipped, no info: %v\n", p.NodeID, err)
		return "", nil
	}
	if info.GetVersion() == version {
		return "already at " + version, nil
	}
	key := info.GetGoos() + "/" + info.GetGoarch()
	payload, ok := payloads[key]
	if !ok {
		return "", fmt.Errorf("no artifact for %s (node runs %s)", key, info.GetVersion())
	}

	sctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	link, err = dialPeer(sctx, n, p, via)
	if err != nil {
		return "", fmt.Errorf("reconnect for upgrade: %w", err)
	}
	detail, err := pushUpgrade(sctx, link, payload, version)
	link.Close()
	if err != nil {
		return "", err
	}
	if detail != "installed" {
		return "", fmt.Errorf("not installed: %s", detail)
	}

	// Wait for it to come back at the new version. Reporting success on the
	// install alone would call an upgrade done before the node is serving again.
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		time.Sleep(2 * time.Second)
		l, err := dialPeer(sctx, n, p, via)
		if err != nil {
			continue
		}
		got, err := fetchInfo(sctx, l)
		l.Close()
		if err == nil && got.GetVersion() == version {
			return "upgraded " + info.GetVersion() + " → " + version, nil
		}
	}
	return "", fmt.Errorf("did not come back at %s within %s", version, wait)
}

func dialPeer(ctx context.Context, n *node.Node, p store.Peer, via string) (transport.Link, error) {
	// Direct first: the relay cannot relay to itself, and a peer with a
	// reachable address needs no detour. Fall back to the relay otherwise.
	var lastErr error
	if p.LastAddr != "" {
		// Auto tries QUIC then TCP: a node reachable only over TCP must not be
		// written off as unreachable.
		dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		link, err := transport.DialWithRetryMode(dctx, p.LastAddr, n.ID, transport.ModeAuto, 1)
		cancel()
		if err == nil {
			return link, nil
		}
		lastErr = err
	}
	if via != "" {
		// A relay stream the target has not opened yet is a timing problem, not
		// a dead node; give it a few attempts.
		for attempt := 0; attempt < 3; attempt++ {
			link, err := transport.DialRelay(ctx, via, n.ID, p.NodeID)
			if err == nil {
				return link, nil
			}
			lastErr = err
			time.Sleep(2 * time.Second)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no address")
	}
	return nil, lastErr
}

func fetchInfo(ctx context.Context, link transport.Link) (*raav1.InfoReply, error) {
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

func pushUpgrade(ctx context.Context, link transport.Link, payload []byte, version string) (string, error) {
	stream, err := link.OpenStream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()

	sumRaw := sha256.Sum256(payload)
	sum := hex.EncodeToString(sumRaw[:])
	req := &raav1.StreamOpen{Kind: &raav1.StreamOpen_Manage{Manage: &raav1.ManageRequest{
		Op: "upgrade", Version: version, Sha256: sum, Size: int64(len(payload)),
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

func splitArtifact(entry string) (key, path string, ok bool) {
	for i := 0; i < len(entry); i++ {
		if entry[i] == '=' {
			return entry[:i], entry[i+1:], true
		}
	}
	return "", "", false
}
