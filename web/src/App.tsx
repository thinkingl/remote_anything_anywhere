import { useCallback, useEffect, useMemo, useState } from "react";
import { api, ApiError } from "./api";
import { LangContext, LANGUAGES, initialLang, useT, type Lang } from "./i18n";
import type { AuditEntry, ClusterNode, Grant, Job, NetResult, Peer, Resource, SelfInfo } from "./api";

type Tab = "overview" | "peers" | "resources" | "grants" | "audit" | "jobs" | "net";

const TABS: { id: Tab; label: string }[] = [
  { id: "overview", label: "Overview" },
  { id: "peers", label: "Peers" },
  { id: "resources", label: "Resources" },
  { id: "grants", label: "Grants" },
  { id: "audit", label: "Audit" },
  { id: "jobs", label: "Jobs" },
  { id: "net", label: "Net" },
];

const POLL_MS = 3000;

function groupID(id: string): string {
  if (id.length !== 16) return id;
  return `${id.slice(0, 4)}-${id.slice(4, 8)}-${id.slice(8, 12)}-${id.slice(12)}`;
}

function when(micros: number): string {
  if (!micros) return "—";
  return new Date(micros / 1000).toLocaleString();
}

function since(micros: number, t: (key: string, vars?: Record<string, string | number>) => string): string {
  if (!micros) return t("never expires");
  const d = new Date(micros / 1000).toLocaleString();
  return d && new Date(micros / 1000).getTime() < Date.now()
    ? t("expired {time}", { time: d })
    : t("until {time}", { time: d });
}

export default function App() {
  const t = useT();
  const [lang, setLang] = useState<Lang>(initialLang);
  const [tab, setTab] = useState<Tab>("overview");
  const [self, setSelf] = useState<SelfInfo | null>(null);
  const [peers, setPeers] = useState<Peer[]>([]);
  const [resources, setResources] = useState<Resource[]>([]);
  const [nodes, setNodes] = useState<ClusterNode[]>([]);
  const [jobs, setJobs] = useState<Job[]>([]);
  const [nodeName, setNodeName] = useState("");
  const [clusterName, setClusterName] = useState("");
  const [entryAddrs, setEntryAddrs] = useState("");
  const [entryRoles, setEntryRoles] = useState("relay");
  const [grants, setGrants] = useState<Grant[]>([]);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    localStorage.setItem("raa.lang", lang);
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  }, [lang]);

  const refresh = useCallback(async () => {
    try {
      const [s, p, r, g, a, c, pe, nm, jb] = await Promise.all([
        api.self(),
        api.peers(),
        api.resources(),
        api.grants(),
        api.audit(50),
        api.cluster().catch(() => ({ current: "", nodes: [] as ClusterNode[] })),
        api.publicEntry().catch(() => ({ addresses: [] as string[], roles: [] as string[] })),
        api.names().catch(() => ({ node_name: "", cluster_name: "" })),
        api.jobs().catch(() => ({ jobs: [] as Job[] })),
      ]);
      setSelf(s);
      setPeers(p.peers ?? []);
      setResources(r.resources ?? []);
      setNodes(c.nodes ?? []);
      setEntryAddrs((pe.addresses ?? []).join(","));
      setEntryRoles((pe.roles ?? []).join(","));
      setJobs(jb.jobs ?? []);
      setNodeName(nm.node_name ?? "");
      setClusterName(nm.cluster_name ?? "");
      setGrants(g.grants ?? []);
      setAudit(a.entries ?? []);
      setError(null);
    } catch (err) {
      setError(err instanceof ApiError ? `${err.message}` : String(err));
    }
  }, []);

  useEffect(() => {
    void refresh();
    const timer = setInterval(() => void refresh(), POLL_MS);
    return () => clearInterval(timer);
  }, [refresh]);

  const mutate = useCallback(
    async (fn: () => Promise<unknown>) => {
      setBusy(true);
      try {
        await fn();
        await refresh();
      } catch (err) {
        setError(err instanceof ApiError ? err.message : String(err));
      } finally {
        setBusy(false);
      }
    },
    [refresh],
  );

  return (
    <LangContext.Provider value={{ lang, setLang }}>
    <main>
      <header>
        <h1>Remote Anything Anywhere</h1>
        <span className="muted">
          {self ? (
            <>
              {nodeName || t("unnamed node")} <span className="mono">({groupID(self.node_id)})</span>
              {" · "}{clusterName || t("unnamed cluster")}
              {" · "}v{self.version}
            </>
          ) : (
            t("connecting…")
          )}
        </span>
        <select
          aria-label="language"
          value={lang}
          onChange={(e) => setLang(e.target.value as Lang)}
          style={{ marginLeft: "auto" }}
        >
          {LANGUAGES.map((l) => (
            <option key={l.id} value={l.id}>{l.label}</option>
          ))}
        </select>
      </header>

      {error && <div className="error">{error}</div>}

      <nav>
        {TABS.map((item) => (
          <button
            key={item.id}
            aria-selected={tab === item.id}
            onClick={() => setTab(item.id)}
          >
            {t(item.label)}
          </button>
        ))}
      </nav>

      {tab === "overview" && (
        <Overview self={self} peers={peers} resources={resources} grants={grants} nodes={nodes} nodeName={nodeName} clusterName={clusterName} />
      )}
      {tab === "peers" && <Peers peers={peers} />}
      {tab === "resources" && (
        <>
          <NamesForm
            nodeName={nodeName}
            clusterName={clusterName}
            onNodeName={setNodeName}
            onClusterName={setClusterName}
            onSaved={refresh}
          />
          <PublicEntryForm
            addresses={entryAddrs}
            roles={entryRoles}
            onAddresses={setEntryAddrs}
            onRoles={setEntryRoles}
            onSaved={refresh}
          />
          <Resources nodes={nodes} resources={resources} />
        </>
      )}
      {tab === "grants" && (
        <GrantsTab
          peers={peers}
          resources={resources}
          grants={grants}
          busy={busy}
          onGrant={(peer, resource, ttl) =>
            mutate(() => api.createGrant(peer, resource, ttl))
          }
          onRevoke={(peer, resource) => mutate(() => api.revokeGrant(peer, resource))}
        />
      )}
      {tab === "audit" && <Audit entries={audit} />}
      {tab === "net" && <NetTest nodes={nodes} />}
      {tab === "jobs" && <JobsView jobs={jobs} busy={busy} onStart={(v) => mutate(() => api.startUpgrade(v))} onCancel={(id) => mutate(() => api.cancelJob(id))} />}
    </main>
    </LangContext.Provider>
  );
}

function Overview({
  self,
  peers,
  resources,
  grants,
  nodes,
  nodeName,
  clusterName,
}: {
  self: SelfInfo | null;
  peers: Peer[];
  resources: Resource[];
  grants: Grant[];
  nodes: ClusterNode[];
  nodeName: string;
  clusterName: string;
}) {
  const clusterMembers = useMemo(
    () => peers.filter((p) => p.relation === "cluster").length,
    [peers],
  );
  const t = useT();
  if (!self) return <div className="empty">{t("Loading…")}</div>;
  return (
    <>
      <dl className="meta">
        <dt className="muted">{t("Node")}</dt>
        <dd>
          {nodeName || <span className="mono">{groupID(self.node_id)}</span>}
          {nodeName && <span className="mono muted" style={{ marginLeft: "0.5rem", fontSize: "0.85em" }}>{groupID(self.node_id)}</span>}
        </dd>
        <dt className="muted">{t("Cluster")}</dt>
        <dd>
          {clusterName || <span className="mono">{self.cluster_id}</span>}
          {clusterName && <span className="mono muted" style={{ marginLeft: "0.5rem", fontSize: "0.85em" }}>{self.cluster_id}</span>}
        </dd>
        <dt className="muted">{t("Public key")}</dt>
        <dd className="mono">{self.public_key}</dd>
        <dt className="muted">{t("Peers count")}</dt>
        <dd>
          {t("{total} total · {cluster} in this cluster · {friends} friends", {
            total: peers.length,
            cluster: clusterMembers,
            friends: peers.length - clusterMembers,
          })}
        </dd>
        <dt className="muted">{t("Resources count")}</dt>
        <dd>{t("{n} shared", { n: resources.length })}</dd>
        <dt className="muted">{t("Grants count")}</dt>
        <dd>{t("{n} issued", { n: grants.length })}</dd>
      </dl>
      <Topology nodes={nodes} />
      <ClusterTable nodes={nodes} />
    </>
  );
}

// Topology draws the shape of the cluster: nodes around this one, edges for
// every link a node reported. An edge is evidence, not a guess: a node said it
// holds that connection.
export function Topology({ nodes }: { nodes: ClusterNode[] }) {
  const t = useT();
  if (nodes.length === 0) {
    return <div className="muted" style={{ fontSize: "0.9em" }}>{t("No cluster view yet.")}</div>;
  }
  const W = 720, H = 360, cx = W / 2, cy = H / 2, radius = Math.min(W, H) / 2 - 70;
  const current = nodes.find((n) => n.current)?.node_id;
  const others = nodes.filter((n) => !n.current);
  const pos = new Map<string, { x: number; y: number }>();
  others.forEach((n, i) => {
    const angle = (2 * Math.PI * i) / Math.max(others.length, 1) - Math.PI / 2;
    pos.set(n.node_id, { x: cx + radius * Math.cos(angle), y: cy + radius * Math.sin(angle) });
  });
  if (current) pos.set(current, { x: cx, y: cy });

  const rank: Record<string, number> = { quic: 0, tcp: 1, relay: 2 };
  const edges = new Map<string, { a: string; b: string; mode: string }>();
  for (const n of nodes) {
    for (const l of n.links ?? []) {
      if (!pos.has(n.node_id) || !pos.has(l.peer_id)) continue;
      const key = [n.node_id, l.peer_id].sort().join("|");
      const prev = edges.get(key);
      if (!prev || (rank[l.mode] ?? 9) < (rank[prev.mode] ?? 9)) {
        edges.set(key, { a: n.node_id, b: l.peer_id, mode: l.mode });
      }
    }
  }

  return (
    <section style={{ margin: "1.5rem 0" }}>
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.4rem" }}>{t("Topology")}</h3>
      <svg viewBox={`0 0 ${W} ${H}`} style={{ width: "100%", maxWidth: W, border: "1px solid #2a2f3a", borderRadius: 6 }}>
        {[...edges.values()].map((e) => {
          const a = pos.get(e.a)!;
          const b = pos.get(e.b)!;
          return (
            <g key={e.a + e.b}>
              <line x1={a.x} y1={a.y} x2={b.x} y2={b.y} stroke={e.mode === "relay" ? "#6b7280" : "#4b8bbe"} strokeDasharray={e.mode === "relay" ? "6 4" : undefined} strokeWidth={1.5} />
              <text x={(a.x + b.x) / 2} y={(a.y + b.y) / 2 - 4} fill="#8b93a7" fontSize="10" textAnchor="middle">{e.mode}</text>
            </g>
          );
        })}
        {nodes.map((n) => {
          const p = pos.get(n.node_id);
          if (!p) return null;
          const fill = n.current ? "#4b8bbe" : n.reachable ? "#2f6b4f" : "#5b3030";
          const label = n.name || groupID(n.node_id).slice(0, 9);
          return (
            <g key={n.node_id}>
              <circle cx={p.x} cy={p.y} r={n.current ? 22 : 16} fill={fill} stroke="#0f1218" strokeWidth={2} />
              <text x={p.x} y={p.y + 4} fill="#e6e9ef" fontSize="10" textAnchor="middle">{n.current ? "this" : ""}</text>
              <text x={p.x} y={p.y + (n.current ? 40 : 34)} fill="#c9d1e0" fontSize="11" textAnchor="middle">{label}</text>
              <text x={p.x} y={p.y + (n.current ? 54 : 48)} fill="#8b93a7" fontSize="10" textAnchor="middle">{n.version || "?"}</text>
            </g>
          );
        })}
      </svg>
    </section>
  );
}

export function ClusterTable({ nodes }: { nodes: ClusterNode[] }) {
  const t = useT();
  if (nodes.length === 0) return null;
  return (
    <section style={{ marginBottom: "1.5rem" }}>
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.4rem" }}>{t("Nodes")}</h3>
      <table>
        <thead>
          <tr>
            <th>{t("Node")}</th>
            <th>{t("Address")}</th>
            <th>{t("Version")}</th>
            <th>{t("State")}</th>
            <th>{t("Resources")}</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {nodes.map((n) => (
            <tr key={n.node_id}>
              <td>
                <div>
                  {n.name || <span className="mono">{groupID(n.node_id)}</span>}
                  {n.current && <span className="tag" style={{ marginLeft: "0.4rem" }}>{t("current")}</span>}
                </div>
                {n.name && (
                  <div className="mono muted" style={{ fontSize: "0.85em" }}>{groupID(n.node_id)}</div>
                )}
              </td>
              <td className="mono muted">{(n.addrs ?? []).join(", ") || "—"}</td>
              <td className="mono muted">{n.version || "?"}</td>
              <td><span className="tag">{n.reachable ? (n.current ? t("current") : "ok") : t("unreachable")}</span></td>
              <td className="muted">{(n.resources ?? []).length} · {(n.resources ?? []).map((r) => r.id).join(", ") || "—"}</td>
              <td>
                {n.console_url ? (
                  <a href={n.console_url} target="_blank" rel="noreferrer">{t("open")}</a>
                ) : (
                  <span className="muted">—</span>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}

function Peers({ peers }: { peers: Peer[] }) {
  const t = useT();
  if (peers.length === 0) {
    return (
      <div className="empty">
        {t("No peers yet. Run")} <code>raa invite</code> {t("on this node and")}{" "}
        <code>raa pair</code> {t("on the other.")}
      </div>
    );
  }
  return (
    <table>
      <thead>
        <tr>
          <th>{t("Node")}</th>
          <th>{t("Relation")}</th>
          <th>{t("Alias")}</th>
          <th>{t("Last address")}</th>
          <th>{t("Added")}</th>
        </tr>
      </thead>
      <tbody>
        {peers.map((p) => (
          <tr key={p.node_id}>
            <td className="mono">{groupID(p.node_id)}</td>
            <td>
              <span className="tag">{p.relation}</span>
            </td>
            <td>{p.alias || "—"}</td>
            <td className="mono muted">{p.last_addr || "—"}</td>
            <td className="muted">{when(p.created_at)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function NamesForm({
  nodeName,
  clusterName,
  onNodeName,
  onClusterName,
  onSaved,
}: {
  nodeName: string;
  clusterName: string;
  onNodeName: (v: string) => void;
  onClusterName: (v: string) => void;
  onSaved: () => void;
}) {
  const t = useT();
  const [message, setMessage] = useState("");
  async function save() {
    try {
      await api.saveNames(nodeName, clusterName);
      setMessage("saved");
      onSaved();
    } catch (e) {
      setMessage(e instanceof Error ? e.message : String(e));
    }
  }
  return (
    <section style={{ marginBottom: "1.5rem", border: "1px solid #2a2f3a", borderRadius: 6, padding: "0.75rem" }}>
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>{t("Names")}</h3>
      <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
        {t("Display names only. The node id and cluster id stay the real identity.")}
      </div>
      <label style={{ display: "block", marginBottom: "0.4rem" }}>
        {t("node name")}{" "}
        <input value={nodeName} onChange={(e) => onNodeName(e.target.value)} placeholder={t("living room pi")} style={{ width: "16rem" }} />
      </label>
      <label style={{ display: "block", marginBottom: "0.5rem" }}>
        {t("cluster name")}{" "}
        <input value={clusterName} onChange={(e) => onClusterName(e.target.value)} placeholder={t("my home")} style={{ width: "16rem" }} />
      </label>
      <button onClick={save}>{t("save")}</button>
      {message && <span className="muted" style={{ marginLeft: "0.75rem" }}>{t(message)}</span>}
    </section>
  );
}

function PublicEntryForm({
  addresses,
  roles,
  onAddresses,
  onRoles,
  onSaved,
}: {
  addresses: string;
  roles: string;
  onAddresses: (v: string) => void;
  onRoles: (v: string) => void;
  onSaved: () => void;
}) {
  const t = useT();
  const [message, setMessage] = useState("");

  async function save() {
    const list = addresses.split(",").map((s) => s.trim()).filter(Boolean);
    const roleList = roles.split(",").map((s) => s.trim()).filter(Boolean);
    try {
      await api.savePublicEntry(list, roleList);
      setMessage("saved");
      onSaved();
    } catch (e) {
      setMessage(e instanceof Error ? e.message : String(e));
    }
  }

  async function remove() {
    try {
      await api.deletePublicEntry();
      setMessage("deleted");
      onSaved();
    } catch (e) {
      setMessage(e instanceof Error ? e.message : String(e));
    }
  }

  return (
    <section style={{ marginBottom: "1.5rem", border: "1px solid #2a2f3a", borderRadius: 6, padding: "0.75rem" }}>
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>{t("Public entry")}</h3>
      <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
        {t("Where other nodes reach this one from the internet. Nothing can discover this for you, so declare it here.")}
      </div>
      <label style={{ display: "block", marginBottom: "0.4rem" }}>
        {t("addresses")}{" "}
        <input
          value={addresses}
          onChange={(e) => onAddresses(e.target.value)}
          placeholder="lizhixing.top:3000"
          style={{ width: "18rem" }}
        />
      </label>
      <label style={{ display: "block", marginBottom: "0.5rem" }}>
        {t("roles")}{" "}
        <input
          value={roles}
          onChange={(e) => onRoles(e.target.value)}
          placeholder="relay,signal"
          style={{ width: "12rem" }}
        />
      </label>
      <button onClick={save}>{t("save")}</button>{" "}
      <button onClick={remove}>{t("delete")}</button>
      {message && <span className="muted" style={{ marginLeft: "0.75rem" }}>{t(message)}</span>}
    </section>
  );
}

function Resources({ nodes, resources }: { nodes: ClusterNode[]; resources: Resource[] }) {
  const t = useT();
  // The cluster view is authoritative when it is available; the local list is
  // the fallback for a node that has not been added to a cluster yet.
  const groups: ClusterNode[] =
    nodes.length > 0
      ? nodes
      : [{ node_id: "", alias: "", current: true, reachable: true, resources }];

  return (
    <>
      {groups.map((n) => (
        <section key={n.node_id || "local"} style={{ marginBottom: "1.5rem" }}>
          <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.4rem" }}>
            <span className="mono">{n.node_id ? groupID(n.node_id) : t("this node")}</span>
            {n.current && <span className="tag" style={{ marginLeft: "0.5rem" }}>{t("current")}</span>}
            {!n.reachable && <span className="tag" style={{ marginLeft: "0.5rem" }}>{t("unreachable")}</span>}
            {n.alias && <span className="muted" style={{ marginLeft: "0.5rem" }}>{n.alias}</span>}
          </h3>
          {!n.reachable ? (
            <div className="muted" style={{ fontSize: "0.9em" }}>{n.error || t("no route to this node")}</div>
          ) : (n.resources ?? []).length === 0 ? (
            <div className="muted" style={{ fontSize: "0.9em" }}>{t("shares nothing")}</div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>{t("ID")}</th>
                  <th>{t("Kind")}</th>
                  <th>{t("Title")}</th>
                  <th>{t("Visibility")}</th>
                  <th>{t("Operations")}</th>
                </tr>
              </thead>
              <tbody>
                {(n.resources ?? []).map((r) => (
                  <tr key={r.id}>
                    <td className="mono">{r.id}</td>
                    <td className="mono muted">{r.kind}</td>
                    <td>{r.title}</td>
                    <td><span className="tag">{r.visibility}</span></td>
                    <td className="mono muted">{r.operations.join(", ")}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
      ))}
    </>
  );
}

function GrantsTab({
  peers,
  resources,
  grants,
  busy,
  onGrant,
  onRevoke,
}: {
  peers: Peer[];
  resources: Resource[];
  grants: Grant[];
  busy: boolean;
  onGrant: (peer: string, resource: string, ttl: number) => void;
  onRevoke: (peer: string, resource: string) => void;
}) {
  const t = useT();
  const [peer, setPeer] = useState("");
  const [resource, setResource] = useState("");
  const [ttl, setTtl] = useState(3600);

  const friends = peers.filter((p) => p.relation === "friend");

  return (
    <>
      <div style={{ display: "flex", gap: "0.5rem", alignItems: "end", marginBottom: "1.25rem", flexWrap: "wrap" }}>
        <label>
          <div className="muted">{t("Friend")}</div>
          <select value={peer} onChange={(e) => setPeer(e.target.value)}>
            <option value="">{t("select…")}</option>
            {friends.map((p) => (
              <option key={p.node_id} value={p.node_id}>
                {groupID(p.node_id)}
              </option>
            ))}
          </select>
        </label>
        <label>
          <div className="muted">{t("Resource")}</div>
          <select value={resource} onChange={(e) => setResource(e.target.value)}>
            <option value="">{t("select…")}</option>
            {resources.map((r) => (
              <option key={r.id} value={r.id}>
                {r.id}
              </option>
            ))}
          </select>
        </label>
        <label>
          <div className="muted">{t("TTL")}</div>
          <select value={ttl} onChange={(e) => setTtl(Number(e.target.value))}>
            <option value={3600}>{t("1 hour")}</option>
            <option value={86400}>{t("1 day")}</option>
            <option value={0}>{t("no expiry")}</option>
          </select>
        </label>
        <button
          className="action"
          disabled={busy || !peer || !resource}
          onClick={() => {
            onGrant(peer, resource, ttl);
            setPeer("");
            setResource("");
          }}
        >
          {t("Grant")}
        </button>
      </div>

      {grants.length === 0 ? (
        <div className="empty">{t("No grants issued.")}</div>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("Peer")}</th>
              <th>{t("Resource")}</th>
              <th>{t("Validity")}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {grants.map((g) => (
              <tr key={`${g.peer_id}/${g.resource_id}`}>
                <td className="mono">{groupID(g.peer_id)}</td>
                <td className="mono">{g.resource_id}</td>
                <td className="muted">{since(g.expires_at, t)}</td>
                <td>
                  <button
                    className="action"
                    disabled={busy}
                    onClick={() => onRevoke(g.peer_id, g.resource_id)}
                  >
                    {t("Revoke")}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

export function NetTest({ nodes }: { nodes: ClusterNode[] }) {
  const t = useT();
  const others = nodes.filter((n) => !n.current);
  const relayAddr = (() => {
    for (const n of nodes) {
      for (const r of n.resources ?? []) {
        if (r.kind === "net.public-entry" && r.params?.addresses) return r.params.addresses.split(",")[0];
      }
    }
    return "";
  })();
  const [peer, setPeer] = useState(others[0]?.node_id ?? "");
  const [executor, setExecutor] = useState("");
  const [via, setVia] = useState(relayAddr);
  const [durationS, setDurationS] = useState(20);
  const [intervalMs, setIntervalMs] = useState(500);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<NetResult | null>(null);

  async function start() {
    setRunning(true);
    setError("");
    setResult(null);
    try {
      const { id } = await api.startPing({
        peer, via, executor, duration_s: durationS, interval_ms: intervalMs, timeout_ms: 2000,
      });
      for (;;) {
        await new Promise((r) => setTimeout(r, 1000));
        const resp = await api.pingResult(id);
        if (resp.state === "done") {
          setResult(resp.result);
          break;
        }
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRunning(false);
    }
  }

  const ms = (ns: number) => `${(ns / 1e6).toFixed(1)}ms`;

  return (
    <>
      <section style={{ marginBottom: "1.5rem", border: "1px solid #2a2f3a", borderRadius: 6, padding: "0.75rem" }}>
        <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>{t("Network test")}</h3>
        <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
          {t("Sends probes over the real path to the target and separates loss from blackout windows.")}
        </div>
        <label>{t("target")}{" "}
          <select value={peer} onChange={(e) => setPeer(e.target.value)}>
            {others.map((n) => (
              <option key={n.node_id} value={n.node_id}>{n.name || groupID(n.node_id)}</option>
            ))}
          </select>
        </label>{" "}
        <label>{t("executed by")}{" "}
          <select value={executor} onChange={(e) => setExecutor(e.target.value)}>
            <option value="">{t("this node")}</option>
            {nodes.map((n) => (
              <option key={n.node_id} value={n.node_id}>{n.name || groupID(n.node_id)}</option>
            ))}
          </select>
        </label>{" "}
        <label>{t("via")}{" "}
          <input value={via} onChange={(e) => setVia(e.target.value)} style={{ width: "14rem" }} />
        </label>{" "}
        <label>{t("seconds")}{" "}
          <input type="number" value={durationS} onChange={(e) => setDurationS(Number(e.target.value))} style={{ width: "4rem" }} />
        </label>{" "}
        <label>{t("interval ms")}{" "}
          <input type="number" value={intervalMs} onChange={(e) => setIntervalMs(Number(e.target.value))} style={{ width: "5rem" }} />
        </label>{" "}
        <button disabled={running || !peer || !via} onClick={start}>{running ? t("running…") : t("start")}</button>
        {error && <span className="error" style={{ marginLeft: "0.75rem" }}>{error}</span>}
      </section>

      {result && (
        <section>
          {result.error && <div className="error">{result.error}</div>}
          <dl className="meta">
            <dt className="muted">{t("sent")}</dt><dd>{result.sent}</dd>
            <dt className="muted">{t("received")}</dt><dd>{result.received}</dd>
            <dt className="muted">{t("lost")}</dt><dd>{result.loss_pct.toFixed(1)}% (link {result.link_fail}, timeout {result.timeout}, bad {result.bad})</dd>
            <dt className="muted">RTT</dt><dd>min {ms(result.min_ns)} · avg {ms(result.avg_ns)} · p50 {ms(result.p50_ns)} · p95 {ms(result.p95_ns)} · max {ms(result.max_ns)}</dd>
            <dt className="muted">{t("reconnects")}</dt><dd>{result.reconnects}</dd>
            <dt className="muted">{t("outages")}</dt>
            <dd>
              {(result.outages ?? []).length === 0 ? "none" : (result.outages ?? []).map((o) => (
                <div key={o.from}>
                  {o.from} → {o.to} ({(o.duration_ns / 1e9).toFixed(1)}s, {o.probes} probes, {o.kind})
                </div>
              ))}
            </dd>
          </dl>
        </section>
      )}
    </>
  );
}

export function JobsView({
  jobs,
  busy,
  onStart,
  onCancel,
}: {
  jobs: Job[];
  busy: boolean;
  onStart: (version: string) => void;
  onCancel: (id: string) => void;
}) {
  const t = useT();
  const [version, setVersion] = useState("");
  return (
    <>
      <section style={{ marginBottom: "1.5rem", border: "1px solid #2a2f3a", borderRadius: 6, padding: "0.75rem" }}>
        <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>{t("Cluster upgrade")}</h3>
        <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
          {t("Uses the artifacts already placed in the data directory. The job survives a restart, including this node's own.")}
        </div>
        <label>
          {t("target version")}{" "}
          <input value={version} onChange={(e) => setVersion(e.target.value)} placeholder="0.8.2" style={{ width: "10rem" }} />
        </label>{" "}
        <button disabled={busy || !version} onClick={() => onStart(version)}>
          {t("upgrade cluster")}
        </button>
      </section>

      {jobs.length === 0 ? (
        <div className="empty">{t("No jobs yet.")}</div>
      ) : (
        jobs.map((j) => (
          <section key={j.id} style={{ marginBottom: "1.25rem" }}>
            <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.4rem" }}>
              <span className="mono">{j.id}</span> <span className="tag">{j.state}</span>{" "}
              <span className="muted">{j.kind}</span>{" "}
              {(j.state === "pending" || j.state === "running") && (
                <button className="action" disabled={busy} onClick={() => onCancel(j.id)}>
                  {t("cancel")}
                </button>
              )}
            </h3>
            {j.error && <div className="error">{j.error}</div>}
            <table>
              <thead>
                <tr>
                  <th>#</th>
                  <th>{t("Node")}</th>
                  <th>{t("State")}</th>
                  <th>{t("Detail")}</th>
                </tr>
              </thead>
              <tbody>
                {(j.steps ?? []).map((s) => (
                  <tr key={s.idx}>
                    <td className="muted">{s.idx}</td>
                    <td className="mono">{groupID(s.node_id)}</td>
                    <td><span className="tag">{s.state}</span></td>
                    <td className="muted">{s.detail}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        ))
      )}
    </>
  );
}

function Audit({ entries }: { entries: AuditEntry[] }) {
  const t = useT();
  if (entries.length === 0) return <div className="empty">{t("No audit entries.")}</div>;
  return (
    <table>
      <thead>
        <tr>
          <th>{t("When")}</th>
          <th>{t("Action")}</th>
          <th>{t("Actor")}</th>
          <th>{t("Target")}</th>
          <th>{t("Result")}</th>
        </tr>
      </thead>
      <tbody>
        {entries.map((e) => (
          <tr key={e.id}>
            <td className="muted">{when(e.ts)}</td>
            <td className="mono">{e.action}</td>
            <td className="mono muted">{e.actor}</td>
            <td className="mono muted">{e.target}</td>
            <td>
              <span className="tag">{e.result}</span>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
