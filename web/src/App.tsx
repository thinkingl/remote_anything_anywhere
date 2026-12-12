import { useCallback, useEffect, useMemo, useState } from "react";
import { api, ApiError } from "./api";
import type { AuditEntry, ClusterNode, Grant, Peer, Resource, SelfInfo } from "./api";

type Tab = "overview" | "peers" | "resources" | "grants" | "audit";

const TABS: { id: Tab; label: string }[] = [
  { id: "overview", label: "Overview" },
  { id: "peers", label: "Peers" },
  { id: "resources", label: "Resources" },
  { id: "grants", label: "Grants" },
  { id: "audit", label: "Audit" },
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

function since(micros: number): string {
  if (!micros) return "never expires";
  const d = new Date(micros / 1000);
  return d.getTime() < Date.now() ? `expired ${d.toLocaleString()}` : `until ${d.toLocaleString()}`;
}

export default function App() {
  const [tab, setTab] = useState<Tab>("overview");
  const [self, setSelf] = useState<SelfInfo | null>(null);
  const [peers, setPeers] = useState<Peer[]>([]);
  const [resources, setResources] = useState<Resource[]>([]);
  const [nodes, setNodes] = useState<ClusterNode[]>([]);
  const [nodeName, setNodeName] = useState("");
  const [clusterName, setClusterName] = useState("");
  const [entryAddrs, setEntryAddrs] = useState("");
  const [entryRoles, setEntryRoles] = useState("relay");
  const [grants, setGrants] = useState<Grant[]>([]);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const refresh = useCallback(async () => {
    try {
      const [s, p, r, g, a, c, pe, nm] = await Promise.all([
        api.self(),
        api.peers(),
        api.resources(),
        api.grants(),
        api.audit(50),
        api.cluster().catch(() => ({ current: "", nodes: [] as ClusterNode[] })),
        api.publicEntry().catch(() => ({ addresses: [] as string[], roles: [] as string[] })),
        api.names().catch(() => ({ node_name: "", cluster_name: "" })),
      ]);
      setSelf(s);
      setPeers(p.peers ?? []);
      setResources(r.resources ?? []);
      setNodes(c.nodes ?? []);
      setEntryAddrs((pe.addresses ?? []).join(","));
      setEntryRoles((pe.roles ?? []).join(","));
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
    <main>
      <header>
        <h1>Remote Anything Anywhere</h1>
        <span className="muted">
          {self ? (
            <>
              {nodeName || "unnamed node"} <span className="mono">({groupID(self.node_id)})</span>
              {" · "}{clusterName || "unnamed cluster"}
              {" · "}v{self.version}
            </>
          ) : (
            "connecting…"
          )}
        </span>
      </header>

      {error && <div className="error">{error}</div>}

      <nav>
        {TABS.map((t) => (
          <button
            key={t.id}
            aria-selected={tab === t.id}
            onClick={() => setTab(t.id)}
          >
            {t.label}
          </button>
        ))}
      </nav>

      {tab === "overview" && (
        <Overview self={self} peers={peers} resources={resources} grants={grants} />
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
    </main>
  );
}

function Overview({
  self,
  peers,
  resources,
  grants,
}: {
  self: SelfInfo | null;
  peers: Peer[];
  resources: Resource[];
  grants: Grant[];
}) {
  const clusterMembers = useMemo(
    () => peers.filter((p) => p.relation === "cluster").length,
    [peers],
  );
  if (!self) return <div className="empty">Loading…</div>;
  return (
    <>
      <dl className="meta">
        <dt className="muted">Node</dt>
        <dd className="mono">{groupID(self.node_id)}</dd>
        <dt className="muted">Cluster</dt>
        <dd className="mono">{self.cluster_id}</dd>
        <dt className="muted">Public key</dt>
        <dd className="mono">{self.public_key}</dd>
        <dt className="muted">Peers</dt>
        <dd>
          {peers.length} total · {clusterMembers} in this cluster ·{" "}
          {peers.length - clusterMembers} friends
        </dd>
        <dt className="muted">Resources</dt>
        <dd>{resources.length} shared</dd>
        <dt className="muted">Grants</dt>
        <dd>{grants.length} issued</dd>
      </dl>
    </>
  );
}

function Peers({ peers }: { peers: Peer[] }) {
  if (peers.length === 0) {
    return <div className="empty">No peers yet. Run <code>raa invite</code> on this node and <code>raa pair</code> on the other.</div>;
  }
  return (
    <table>
      <thead>
        <tr>
          <th>Node</th>
          <th>Relation</th>
          <th>Alias</th>
          <th>Last address</th>
          <th>Added</th>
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
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>Names</h3>
      <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
        Display names only. The node id and cluster id stay the real identity.
      </div>
      <label style={{ display: "block", marginBottom: "0.4rem" }}>
        node name{" "}
        <input value={nodeName} onChange={(e) => onNodeName(e.target.value)} placeholder="living room pi" style={{ width: "16rem" }} />
      </label>
      <label style={{ display: "block", marginBottom: "0.5rem" }}>
        cluster name{" "}
        <input value={clusterName} onChange={(e) => onClusterName(e.target.value)} placeholder="my home" style={{ width: "16rem" }} />
      </label>
      <button onClick={save}>save</button>
      {message && <span className="muted" style={{ marginLeft: "0.75rem" }}>{message}</span>}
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
      <h3 style={{ fontSize: "0.95rem", margin: "0 0 0.5rem" }}>Public entry</h3>
      <div className="muted" style={{ fontSize: "0.85em", marginBottom: "0.5rem" }}>
        Where other nodes reach this one from the internet. Nothing can discover this for you, so declare it here.
      </div>
      <label style={{ display: "block", marginBottom: "0.4rem" }}>
        addresses{" "}
        <input
          value={addresses}
          onChange={(e) => onAddresses(e.target.value)}
          placeholder="lizhixing.top:3000"
          style={{ width: "18rem" }}
        />
      </label>
      <label style={{ display: "block", marginBottom: "0.5rem" }}>
        roles{" "}
        <input
          value={roles}
          onChange={(e) => onRoles(e.target.value)}
          placeholder="relay,signal"
          style={{ width: "12rem" }}
        />
      </label>
      <button onClick={save}>save</button>{" "}
      <button onClick={remove}>delete</button>
      {message && <span className="muted" style={{ marginLeft: "0.75rem" }}>{message}</span>}
    </section>
  );
}

function Resources({ nodes, resources }: { nodes: ClusterNode[]; resources: Resource[] }) {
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
            <span className="mono">{n.node_id ? groupID(n.node_id) : "this node"}</span>
            {n.current && <span className="tag" style={{ marginLeft: "0.5rem" }}>current</span>}
            {!n.reachable && <span className="tag" style={{ marginLeft: "0.5rem" }}>unreachable</span>}
            {n.alias && <span className="muted" style={{ marginLeft: "0.5rem" }}>{n.alias}</span>}
          </h3>
          {!n.reachable ? (
            <div className="muted" style={{ fontSize: "0.9em" }}>{n.error || "no route to this node"}</div>
          ) : n.resources.length === 0 ? (
            <div className="muted" style={{ fontSize: "0.9em" }}>shares nothing</div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>ID</th>
                  <th>Kind</th>
                  <th>Title</th>
                  <th>Visibility</th>
                  <th>Operations</th>
                </tr>
              </thead>
              <tbody>
                {n.resources.map((r) => (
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
  const [peer, setPeer] = useState("");
  const [resource, setResource] = useState("");
  const [ttl, setTtl] = useState(3600);

  const friends = peers.filter((p) => p.relation === "friend");

  return (
    <>
      <div style={{ display: "flex", gap: "0.5rem", alignItems: "end", marginBottom: "1.25rem", flexWrap: "wrap" }}>
        <label>
          <div className="muted">Friend</div>
          <select value={peer} onChange={(e) => setPeer(e.target.value)}>
            <option value="">select…</option>
            {friends.map((p) => (
              <option key={p.node_id} value={p.node_id}>
                {groupID(p.node_id)}
              </option>
            ))}
          </select>
        </label>
        <label>
          <div className="muted">Resource</div>
          <select value={resource} onChange={(e) => setResource(e.target.value)}>
            <option value="">select…</option>
            {resources.map((r) => (
              <option key={r.id} value={r.id}>
                {r.id}
              </option>
            ))}
          </select>
        </label>
        <label>
          <div className="muted">TTL</div>
          <select value={ttl} onChange={(e) => setTtl(Number(e.target.value))}>
            <option value={3600}>1 hour</option>
            <option value={86400}>1 day</option>
            <option value={0}>no expiry</option>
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
          Grant
        </button>
      </div>

      {grants.length === 0 ? (
        <div className="empty">No grants issued.</div>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Peer</th>
              <th>Resource</th>
              <th>Validity</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {grants.map((g) => (
              <tr key={`${g.peer_id}/${g.resource_id}`}>
                <td className="mono">{groupID(g.peer_id)}</td>
                <td className="mono">{g.resource_id}</td>
                <td className="muted">{since(g.expires_at)}</td>
                <td>
                  <button
                    className="action"
                    disabled={busy}
                    onClick={() => onRevoke(g.peer_id, g.resource_id)}
                  >
                    Revoke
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

function Audit({ entries }: { entries: AuditEntry[] }) {
  if (entries.length === 0) return <div className="empty">No audit entries.</div>;
  return (
    <table>
      <thead>
        <tr>
          <th>When</th>
          <th>Action</th>
          <th>Actor</th>
          <th>Target</th>
          <th>Result</th>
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
