package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/clusterinfo"
	"github.com/thinkingl/remote_anything_anywhere/internal/diag"
	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/jobs"
	"github.com/thinkingl/remote_anything_anywhere/internal/names"
	"github.com/thinkingl/remote_anything_anywhere/internal/nettest"
	"github.com/thinkingl/remote_anything_anywhere/internal/node"
	"github.com/thinkingl/remote_anything_anywhere/internal/pairing"
	"github.com/thinkingl/remote_anything_anywhere/internal/peeraddrs"
	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/resource"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// Config is everything the console needs to describe this node.
type Config struct {
	Node     *node.Node
	Registry *resource.Registry
	Version  string
	Token    string

	// Pairing, when set, enables invite-based pairing from the console.
	Pairing *pairing.Manager
	// Cluster builds the cluster-wide node/resource view.
	Cluster *clusterinfo.Aggregator
	// DataDir locates artifacts for jobs started from the console.
	DataDir string
	// Ping runs network tests started from the console.
	Ping *nettest.Runner
	// SelfLinks reports this node's live links, for the topology.
	SelfLinks func() map[string]string
	// Advertise is what invites tell the joiner to dial.
	Advertise []string

	// Now is injected for tests; nil means time.Now.
	Now func() time.Time
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Handler builds the API router.
func Handler(cfg Config) http.Handler {
	api := http.NewServeMux()

	api.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	api.HandleFunc("GET /api/v1/self", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":    cfg.Node.ID.ID.Raw(),
			"public_key": fmt.Sprintf("%x", cfg.Node.ID.Public),
			"cluster_id": cfg.Node.ClusterID,
			"instance":   cfg.Node.Layout.Instance,
			"version":    cfg.Version,
		})
	})

	api.HandleFunc("GET /api/v1/peers", func(w http.ResponseWriter, r *http.Request) {
		peers, err := cfg.Node.Store.ListPeers()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		type peerView struct {
			NodeID    string `json:"node_id"`
			Alias     string `json:"alias"`
			Relation  string `json:"relation"`
			ClusterID string `json:"cluster_id,omitempty"`
			LastAddr  string `json:"last_addr,omitempty"`
			CreatedAt int64  `json:"created_at"`
		}
		out := make([]peerView, 0, len(peers))
		for _, p := range peers {
			out = append(out, peerView{
				NodeID:    p.NodeID.Raw(),
				Alias:     p.Alias,
				Relation:  string(p.Relation),
				ClusterID: p.ClusterID,
				LastAddr:  p.LastAddr,
				CreatedAt: p.CreatedAt,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"peers": out})
	})

	api.HandleFunc("GET /api/v1/resources", func(w http.ResponseWriter, r *http.Request) {
		manifests := cfg.Registry.Manifests()
		type resourceView struct {
			ID         string            `json:"id"`
			Kind       string            `json:"kind"`
			Title      string            `json:"title"`
			Visibility string            `json:"visibility"`
			Operations []string          `json:"operations"`
			Params     map[string]string `json:"params,omitempty"`
		}
		out := make([]resourceView, 0, len(manifests))
		for _, m := range manifests {
			out = append(out, resourceView{
				ID:         m.ID,
				Kind:       m.Kind,
				Title:      m.Title,
				Visibility: string(m.Visibility),
				Operations: m.Operations,
				Params:     m.Params,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"resources": out})
	})

	api.HandleFunc("GET /api/v1/grants", func(w http.ResponseWriter, r *http.Request) {
		grants, err := cfg.Node.Store.ListGrants()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		type grantView struct {
			PeerID     string `json:"peer_id"`
			ResourceID string `json:"resource_id"`
			ExpiresAt  int64  `json:"expires_at"`
			CreatedBy  string `json:"created_by"`
		}
		out := make([]grantView, 0, len(grants))
		for _, g := range grants {
			out = append(out, grantView{
				PeerID:     g.PeerID.Raw(),
				ResourceID: g.ResourceID,
				ExpiresAt:  g.ExpiresAt,
				CreatedBy:  g.CreatedBy,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"grants": out})
	})

	api.HandleFunc("POST /api/v1/grants", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PeerID     string `json:"peer_id"`
			ResourceID string `json:"resource_id"`
			TTLSeconds int64  `json:"ttl_seconds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		if err := cfg.createGrant(req.PeerID, req.ResourceID, req.TTLSeconds); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errInternal) {
				status = http.StatusInternalServerError
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "granted"})
	})

	api.HandleFunc("DELETE /api/v1/grants", func(w http.ResponseWriter, r *http.Request) {
		peer := r.URL.Query().Get("peer_id")
		res := r.URL.Query().Get("resource_id")
		if peer == "" || res == "" {
			writeError(w, http.StatusBadRequest, errors.New("peer_id and resource_id are required"))
			return
		}
		id, err := identity.ParseNodeID(peer)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := cfg.Node.Store.DeleteGrant(id, res); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		_, _ = cfg.Node.Store.AppendAudit(store.AuditEntry{
			Actor: cfg.Node.ID.ID.Raw(), Target: id.Raw(), Action: "grant.revoke", Result: "ok",
		})
		writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
	})

	api.HandleFunc("GET /api/v1/audit", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 || n > 1000 {
				writeError(w, http.StatusBadRequest, errors.New("limit must be between 1 and 1000"))
				return
			}
			limit = n
		}
		entries, err := cfg.Node.Store.ListAudit(limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	})

	// The public entry is configured by hand: nothing about a network can tell
	// this node it has a public address, so the operator declares it.
	// Names are display metadata. Renaming never changes identity, so this is
	// a plain setting rather than a signed membership change.
	api.HandleFunc("GET /api/v1/names", func(w http.ResponseWriter, r *http.Request) {
		n := names.Load(cfg.Node.Store)
		writeJSON(w, http.StatusOK, map[string]string{
			"node_name": n.Node, "cluster_name": n.Cluster,
		})
	})

	api.HandleFunc("PUT /api/v1/names", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NodeName    *string `json:"node_name"`
			ClusterName *string `json:"cluster_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		if req.NodeName != nil {
			if err := names.SaveNode(cfg.Node.Store, *req.NodeName); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
		if req.ClusterName != nil {
			if err := names.SaveCluster(cfg.Node.Store, *req.ClusterName, time.Now().Unix()); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
		n := names.Load(cfg.Node.Store)
		writeJSON(w, http.StatusOK, map[string]string{
			"node_name": n.Node, "cluster_name": n.Cluster,
		})
	})

	api.HandleFunc("GET /api/v1/public-entry", func(w http.ResponseWriter, r *http.Request) {
		raw, ok, err := cfg.Node.Store.GetState(store.StatePublicEntry)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !ok || raw == "" {
			writeJSON(w, http.StatusOK, map[string]any{"addresses": []string{}, "roles": []string{}})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(raw))
	})

	api.HandleFunc("PUT /api/v1/public-entry", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Addresses []string `json:"addresses"`
			Roles     []string `json:"roles"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		entry, err := resource.NewPublicEntry(req.Addresses, req.Roles)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := cfg.Registry.Replace(entry); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		body, _ := json.Marshal(map[string]any{"addresses": entry.Addresses, "roles": entry.Roles})
		if err := cfg.Node.Store.SetState(store.StatePublicEntry, string(body)); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		_, _ = cfg.Node.Store.AppendAudit(store.AuditEntry{
			Actor: cfg.Node.ID.ID.Raw(), Target: "public-entry",
			Action: "resource.public_entry", Result: "ok",
			Detail: string(body),
		})
		writeJSON(w, http.StatusOK, map[string]any{"addresses": entry.Addresses, "roles": entry.Roles})
	})

	api.HandleFunc("DELETE /api/v1/public-entry", func(w http.ResponseWriter, r *http.Request) {
		cfg.Registry.Remove("public-entry")
		if err := cfg.Node.Store.SetState(store.StatePublicEntry, ""); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})

	type jobStepView struct {
		Idx      int    `json:"idx"`
		NodeID   string `json:"node_id"`
		Kind     string `json:"kind"`
		State    string `json:"state"`
		Detail   string `json:"detail"`
		Attempts int    `json:"attempts"`
		Updated  int64  `json:"updated_at"`
	}
	type jobView struct {
		ID        string        `json:"id"`
		Kind      string        `json:"kind"`
		State     string        `json:"state"`
		Error     string        `json:"error,omitempty"`
		CreatedAt int64         `json:"created_at"`
		UpdatedAt int64         `json:"updated_at"`
		Steps     []jobStepView `json:"steps"`
	}

	api.HandleFunc("POST /api/v1/net/ping", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Peer       string `json:"peer"`
			Via        string `json:"via"`
			Addr       string `json:"addr"`
			Executor   string `json:"executor"`
			IntervalMs int    `json:"interval_ms"`
			TimeoutMs  int    `json:"timeout_ms"`
			DurationS  int    `json:"duration_s"`
			Count      int    `json:"count"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		if req.Peer == "" && req.Addr == "" {
			writeError(w, http.StatusBadRequest, errors.New("peer (with via) or addr is required"))
			return
		}
		if cfg.Ping == nil {
			writeError(w, http.StatusNotImplemented, errors.New("network tests are not enabled"))
			return
		}
		opts := nettest.Options{
			Interval: time.Duration(req.IntervalMs) * time.Millisecond,
			Timeout:  time.Duration(req.TimeoutMs) * time.Millisecond,
			Duration: time.Duration(req.DurationS) * time.Second,
			Count:    req.Count,
		}
		var peerID identity.NodeID
		if req.Peer != "" {
			var err error
			peerID, err = identity.ParseNodeID(req.Peer)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
		}
		via := req.Via
		addr := req.Addr
		ident := cfg.Node.ID

		// An executor runs the test with its own identity and its own links:
		// that is how a node the requester cannot dial gets measured.
		if req.Executor != "" && req.Executor != ident.ID.Raw() {
			execID, err := identity.ParseNodeID(req.Executor)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			args, _ := json.Marshal(map[string]any{
				"target": req.Peer, "via": req.Via, "addr": req.Addr,
				"interval_ms": req.IntervalMs, "timeout_ms": req.TimeoutMs,
				"duration_s": req.DurationS, "count": req.Count,
			})
			id := cfg.Ping.StartFunc(func(ctx context.Context) nettest.Result {
				res, err := runRemotePing(ctx, cfg, execID, args, req.Via)
				if err != nil {
					return nettest.Result{Probes: []nettest.Probe{}, Outages: []nettest.Outage{}, Error: err.Error()}
				}
				return res
			})
			writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
			return
		}

		dial := func(ctx context.Context) (transport.Link, error) {
			dctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			if via != "" {
				return transport.DialRelay(dctx, via, ident, peerID)
			}
			return transport.DialWithRetryMode(dctx, addr, ident, transport.ModeAuto, 1)
		}
		id := cfg.Ping.Start(opts, dial)
		writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
	})

	api.HandleFunc("GET /api/v1/net/ping/{id}", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Ping == nil {
			writeError(w, http.StatusNotImplemented, errors.New("network tests are not enabled"))
			return
		}
		state, res, ok := cfg.Ping.Get(r.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, errors.New("no such ping run"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"state": state, "result": res})
	})

	api.HandleFunc("GET /api/v1/diag", func(w http.ResponseWriter, r *http.Request) {
		n := 200
		if v := r.URL.Query().Get("n"); v != "" {
			var parsed int
			if _, err := fmt.Sscanf(v, "%d", &parsed); err == nil && parsed > 0 && parsed <= 400 {
				n = parsed
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": diag.Recent(n)})
	})

	api.HandleFunc("GET /api/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		list, err := cfg.Node.Store.ListJobs()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]jobView, 0, len(list))
		for _, j := range list {
			_, steps, err := cfg.Node.Store.LoadJob(j.ID)
			if err != nil {
				continue
			}
			v := jobView{ID: j.ID, Kind: j.Kind, State: j.State, Error: j.Error, CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt, Steps: []jobStepView{}}
			for _, s := range steps {
				v.Steps = append(v.Steps, jobStepView{Idx: s.Idx, NodeID: s.NodeID, Kind: s.Kind, State: s.State, Detail: s.Detail, Attempts: s.Attempts, Updated: s.UpdatedAt})
			}
			out = append(out, v)
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
	})

	api.HandleFunc("POST /api/v1/jobs/upgrade", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Version string `json:"version"`
			Wait    int    `json:"wait_seconds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		artifacts := jobs.DiscoverArtifacts(cfg.DataDir)
		if len(artifacts) == 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("no artifacts in %s/artifacts (expected raa-<goos>-<goarch>)", cfg.DataDir))
			return
		}
		id, err := jobs.EnqueueClusterUpgrade(cfg.Node.Store, cfg.Node.ID.ID, cfg.DataDir, req.Version, "", artifacts, req.Wait)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
	})

	api.HandleFunc("POST /api/v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if err := cfg.Node.Store.SetJobState(r.PathValue("id"), store.JobCanceled, "canceled from the console"); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "canceled"})
	})

	// Console URLs are where an operator opens a node's own console. The
	// addresses depend on whoever set up the tunnels, so they are configured
	// rather than inferred.
	api.HandleFunc("GET /api/v1/console-urls", func(w http.ResponseWriter, r *http.Request) {
		raw, _, _ := cfg.Node.Store.GetState(store.StateConsoleURLs)
		out := map[string]string{}
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &out)
		}
		writeJSON(w, http.StatusOK, map[string]any{"urls": out})
	})

	api.HandleFunc("PUT /api/v1/console-urls", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NodeID string `json:"node_id"`
			URL    string `json:"url"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		raw, _, _ := cfg.Node.Store.GetState(store.StateConsoleURLs)
		urls := map[string]string{}
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &urls)
		}
		if req.URL == "" {
			delete(urls, req.NodeID)
		} else {
			urls[req.NodeID] = req.URL
		}
		body, _ := json.Marshal(urls)
		if err := cfg.Node.Store.SetState(store.StateConsoleURLs, string(body)); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"urls": urls})
	})

	api.HandleFunc("GET /api/v1/cluster", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Cluster == nil {
			writeError(w, http.StatusNotImplemented, errors.New("cluster view is not enabled"))
			return
		}
		type resourceView struct {
			ID         string            `json:"id"`
			Kind       string            `json:"kind"`
			Title      string            `json:"title"`
			Visibility string            `json:"visibility"`
			Operations []string          `json:"operations"`
			Params     map[string]string `json:"params,omitempty"`
		}
		type linkView struct {
			PeerID string `json:"peer_id"`
			Mode   string `json:"mode"`
		}
		type nodeView struct {
			NodeID     string         `json:"node_id"`
			Name       string         `json:"name,omitempty"`
			Alias      string         `json:"alias,omitempty"`
			Current    bool           `json:"current"`
			Reachable  bool           `json:"reachable"`
			Version    string         `json:"version,omitempty"`
			OS         string         `json:"os,omitempty"`
			Arch       string         `json:"arch,omitempty"`
			Links      []linkView     `json:"links"`
			Addrs      []string       `json:"addrs"`
			ConsoleURL string         `json:"console_url,omitempty"`
			Error      string         `json:"error,omitempty"`
			Resources  []resourceView `json:"resources"`
		}
		rawURLs, _, _ := cfg.Node.Store.GetState(store.StateConsoleURLs)
		consoleURLs := map[string]string{}
		if rawURLs != "" {
			_ = json.Unmarshal([]byte(rawURLs), &consoleURLs)
		}
		nodes := cfg.Cluster.Snapshot(r.Context())
		out := make([]nodeView, 0, len(nodes))
		for _, n := range nodes {
			v := nodeView{
				NodeID: n.NodeID.Raw(), Name: n.Name, Alias: n.Alias, Current: n.Current,
				Reachable: n.Reachable, Error: n.Error, Version: n.Version, OS: n.OS, Arch: n.Arch,
				Resources: []resourceView{}, Links: []linkView{}, Addrs: n.Addrs, ConsoleURL: consoleURLs[n.NodeID.Raw()],
			}
			if n.Current && cfg.SelfLinks != nil {
				for peer, mode := range cfg.SelfLinks() {
					v.Links = append(v.Links, linkView{PeerID: peer, Mode: mode})
				}
			}
			for _, l := range n.Links {
				v.Links = append(v.Links, linkView{PeerID: l.Peer.Raw(), Mode: l.Mode})
			}
			for _, m := range n.Resources {
				v.Resources = append(v.Resources, resourceView{
					ID: m.ID, Kind: m.Kind, Title: m.Title,
					Visibility: string(m.Visibility), Operations: m.Operations, Params: m.Params,
				})
			}
			out = append(out, v)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"current":      cfg.Node.ID.ID.Raw(),
			"cluster_name": names.Load(cfg.Node.Store).Cluster,
			"nodes":        out,
		})
	})

	api.HandleFunc("POST /api/v1/pairing/invites", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Pairing == nil {
			writeError(w, http.StatusNotImplemented, errors.New("pairing is not enabled"))
			return
		}
		var req struct {
			Kind       string `json:"kind"`
			TTLSeconds int64  `json:"ttl_seconds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		kind := pairing.Kind(req.Kind)
		if kind == "" {
			kind = pairing.KindCluster
		}
		ttl := time.Duration(req.TTLSeconds) * time.Second
		inv, err := cfg.Pairing.CreateInvite(cfg.Advertise, kind, ttl)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		code, err := inv.String()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"invite_id":  inv.ID,
			"code":       code,
			"expires_at": inv.ExpiresAt,
		})
	})

	api.HandleFunc("GET /api/v1/pairing/pending", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Pairing == nil {
			writeError(w, http.StatusNotImplemented, errors.New("pairing is not enabled"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pending": cfg.Pairing.ListPending()})
	})

	api.HandleFunc("POST /api/v1/pairing/pending/{id}/confirm", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Pairing == nil {
			writeError(w, http.StatusNotImplemented, errors.New("pairing is not enabled"))
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("malformed request body"))
			return
		}
		if err := cfg.Pairing.Confirm(r.PathValue("id"), req.Code); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "confirmed"})
	})

	api.HandleFunc("POST /api/v1/pairing/pending/{id}/reject", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Pairing == nil {
			writeError(w, http.StatusNotImplemented, errors.New("pairing is not enabled"))
			return
		}
		if err := cfg.Pairing.Reject(r.PathValue("id")); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
	})

	// The page itself is not behind the token: a browser cannot attach a
	// header to a navigation, so the token is injected into the document and
	// every subsequent API call carries it. Assets are public for the same
	// reason -- they contain no secrets.
	var app http.Handler
	built, err := staticHandler(cfg.Token)
	if err != nil {
		// Without the built assets there is nothing meaningful to serve; make
		// the failure obvious instead of returning a blank page.
		app = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "console assets are missing; run `make web`", http.StatusInternalServerError)
		})
	} else {
		app = built
	}

	root := http.NewServeMux()
	root.Handle("/api/", tokenMiddleware(cfg.Token, api))
	root.Handle("/", app)
	return securityHeaders(root)
}

var errInternal = errors.New("console: internal")

func (c Config) createGrant(peerRaw, resourceID string, ttlSeconds int64) error {
	peerID, err := identity.ParseNodeID(peerRaw)
	if err != nil {
		return fmt.Errorf("invalid peer id")
	}
	if _, err := c.Node.Store.GetPeer(peerID); err != nil {
		return fmt.Errorf("unknown peer")
	}
	if _, ok := c.Registry.Lookup(resourceID); !ok {
		return fmt.Errorf("unknown resource")
	}
	var expires int64
	if ttlSeconds > 0 {
		expires = c.now().Add(time.Duration(ttlSeconds) * time.Second).UnixMicro()
	}
	if err := c.Node.Store.UpsertGrant(store.Grant{
		PeerID:     peerID,
		ResourceID: resourceID,
		ExpiresAt:  expires,
		CreatedBy:  c.Node.ID.ID.Raw(),
	}); err != nil {
		return fmt.Errorf("%w", errInternal)
	}
	_, _ = c.Node.Store.AppendAudit(store.AuditEntry{
		Actor: c.Node.ID.ID.Raw(), Target: peerID.Raw(), Action: "grant.create", Result: "ok",
		Detail: fmt.Sprintf(`{"resource":%q}`, resourceID),
	})
	return nil
}

// Server is a running console listener.
type Server struct {
	Config Config
	http   *http.Server
	ln     net.Listener
}

// Listen binds addr and validates that it is loopback.
func Listen(cfg Config, addr string) (*Server, error) {
	if err := RequireLoopback(addr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("console: listen: %w", err)
	}
	return &Server{
		Config: cfg,
		http:   &http.Server{Handler: Handler(cfg), ReadHeaderTimeout: 5 * time.Second},
		ln:     ln,
	}, nil
}

// Addr returns the bound address (useful when addr ended in :0).
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Serve blocks until the server stops.
func (s *Server) Serve() error {
	err := s.http.Serve(s.ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Close shuts the listener down.
func (s *Server) Close() error { return s.http.Close() }

// runRemotePing asks another cluster node to run a ping and returns its result.
func runRemotePing(ctx context.Context, cfg Config, exec identity.NodeID, args []byte, via string) (nettest.Result, error) {
	var res nettest.Result
	link, err := dialExecutor(ctx, cfg, exec, via)
	if err != nil {
		return res, fmt.Errorf("executor unreachable: %w", err)
	}
	defer link.Close()
	stream, err := link.OpenStream(ctx)
	if err != nil {
		return res, err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(14 * time.Minute))
	if err := wire.WriteFrame(stream, &raav1.StreamOpen{
		Kind: &raav1.StreamOpen_Command{Command: &raav1.Command{Op: "ping", Args: args}},
	}); err != nil {
		return res, err
	}
	var reply raav1.CommandResult
	if err := wire.ReadFrame(stream, &reply); err != nil {
		return res, err
	}
	if !reply.GetOk() {
		return res, fmt.Errorf("executor refused: %s", reply.GetError())
	}
	if err := json.Unmarshal(reply.GetData(), &res); err != nil {
		return res, fmt.Errorf("executor returned malformed result: %w", err)
	}
	return res, nil
}

// dialExecutor reaches the executor: direct addresses from the cluster view
// first, then the relay.
func dialExecutor(ctx context.Context, cfg Config, exec identity.NodeID, via string) (transport.Link, error) {
	// The cluster view only has addresses for nodes it could reach. A node
	// that is remembered from earlier exchanges -- the relay itself, reached
	// at a different address than its last dial -- still has its addresses.
	var addrs []string
	seen := map[string]bool{}
	add := func(a string) {
		if a != "" && !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	if cfg.Cluster != nil {
		for _, n := range cfg.Cluster.Snapshot(ctx) {
			if n.NodeID == exec {
				for _, a := range n.Addrs {
					add(a)
				}
				break
			}
		}
	}
	for _, a := range peeraddrs.Load(cfg.Node.Store, exec) {
		add(a)
	}
	var lastErr error
	for _, a := range addrs {
		dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		l, err := transport.DialWithRetryMode(dctx, a, cfg.Node.ID, transport.ModeAuto, 1)
		cancel()
		if err == nil {
			return l, nil
		}
		lastErr = err
	}
	if via != "" {
		return transport.DialRelay(ctx, via, cfg.Node.ID, exec)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("no address for executor")
}
