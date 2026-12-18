// The console token is injected into the page by the server at request time,
// never baked into the bundle: a built asset must not contain a secret.

function token(): string {
  const meta = document.querySelector('meta[name="raa-token"]');
  return meta?.getAttribute("content") ?? "";
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: {
      "X-RAA-Token": token(),
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...(init?.headers ?? {}),
    },
  });

  if (!res.ok) {
    let message = res.statusText;
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) message = body.error;
    } catch {
      // keep the status text
    }
    throw new ApiError(res.status, message);
  }
  return (await res.json()) as T;
}

export interface SelfInfo {
  node_id: string;
  public_key: string;
  cluster_id: string;
  instance: string;
  version: string;
}

export interface Peer {
  node_id: string;
  alias: string;
  relation: string;
  cluster_id?: string;
  last_addr?: string;
  created_at: number;
}

export interface Resource {
  params?: Record<string, string>;
  id: string;
  kind: string;
  title: string;
  visibility: string;
  operations: string[];
}

export interface NodeLink {
  peer_id: string;
  mode: string;
}

export interface ClusterNode {
  node_id: string;
  name?: string;
  version?: string;
  os?: string;
  arch?: string;
  links?: NodeLink[];
  addrs?: string[];
  console_url?: string;
  alias?: string;
  current: boolean;
  reachable: boolean;
  error?: string;
  resources: Resource[];
}

export interface NetProbe {
  seq: number;
  at: string;
  rtt_ns: number;
  ok: boolean;
  kind?: string;
  err?: string;
}
export interface NetOutage {
  from: string;
  to: string;
  duration_ns: number;
  probes: number;
  kind: string;
}
export interface NetResult {
  probes: NetProbe[];
  reconnects: number;
  sent: number;
  received: number;
  loss_pct: number;
  link_fail: number;
  timeout: number;
  bad: number;
  min_ns: number;
  avg_ns: number;
  p50_ns: number;
  p95_ns: number;
  max_ns: number;
  outages: NetOutage[];
  error?: string;
}

export interface JobStep {
  idx: number;
  node_id: string;
  kind: string;
  state: string;
  detail: string;
  attempts: number;
  updated_at: number;
}

export interface Job {
  id: string;
  kind: string;
  state: string;
  error?: string;
  created_at: number;
  updated_at: number;
  steps: JobStep[];
}

export interface Grant {
  peer_id: string;
  resource_id: string;
  expires_at: number;
  created_by: string;
}

export interface AuditEntry {
  ID?: number;
  id?: number;
  ts: number;
  actor: string;
  target: string;
  action: string;
  result: string;
  detail: string;
}

export const api = {
  self: () => request<SelfInfo>("/api/v1/self"),
  peers: () => request<{ peers: Peer[] }>("/api/v1/peers"),
  resources: () => request<{ resources: Resource[] }>("/api/v1/resources"),
  startPing: (body: Record<string, unknown>) =>
    request<{ id: string }>("/api/v1/net/ping", { method: "POST", body: JSON.stringify(body) }),
  pingResult: (id: string) => request<{ state: string; result: NetResult }>(`/api/v1/net/ping/${id}`),
  jobs: () => request<{ jobs: Job[] }>("/api/v1/jobs"),
  startUpgrade: (version: string) =>
    request<{ id: string }>("/api/v1/jobs/upgrade", {
      method: "POST",
      body: JSON.stringify({ version }),
    }),
  cancelJob: (id: string) =>
    request<{ status: string }>(`/api/v1/jobs/${id}/cancel`, { method: "POST" }),
  cluster: () => request<{ current: string; nodes: ClusterNode[] }>("/api/v1/cluster"),
  names: () => request<{ node_name: string; cluster_name: string }>("/api/v1/names"),
  saveNames: (node_name: string, cluster_name: string) =>
    request<{ node_name: string; cluster_name: string }>("/api/v1/names", {
      method: "PUT",
      body: JSON.stringify({ node_name, cluster_name }),
    }),
  publicEntry: () => request<{ addresses: string[]; roles: string[] }>("/api/v1/public-entry"),
  savePublicEntry: (addresses: string[], roles: string[]) =>
    request<{ addresses: string[]; roles: string[] }>("/api/v1/public-entry", {
      method: "PUT",
      body: JSON.stringify({ addresses, roles }),
    }),
  deletePublicEntry: () => request<{ status: string }>("/api/v1/public-entry", { method: "DELETE" }),
  grants: () => request<{ grants: Grant[] }>("/api/v1/grants"),
  audit: (limit = 50) =>
    request<{ entries: AuditEntry[] }>(`/api/v1/audit?limit=${limit}`),

  createGrant: (peer_id: string, resource_id: string, ttl_seconds: number) =>
    request<{ status: string }>("/api/v1/grants", {
      method: "POST",
      body: JSON.stringify({ peer_id, resource_id, ttl_seconds }),
    }),

  revokeGrant: (peer_id: string, resource_id: string) =>
    request<{ status: string }>(
      `/api/v1/grants?peer_id=${encodeURIComponent(peer_id)}&resource_id=${encodeURIComponent(resource_id)}`,
      { method: "DELETE" },
    ),
};
