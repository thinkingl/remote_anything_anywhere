# Remote Anything Anywhere — Requirements

| Field | Value |
| --- | --- |
| Status | Draft, pending review |
| Version | v0.8 |
| Last updated | 2026-12-10 |
| Scope | Product requirements only. **Excludes** architecture and technology choices (technical constraints in §10; see [design.zh-CN.md](./design.zh-CN.md), English pending) |
| Source of truth | The Chinese document [requirements.zh-CN.md](./requirements.zh-CN.md). If the two disagree, the Chinese version wins |

## 0. Changelog

| Version | Date | Change |
| --- | --- | --- |
| v0.1 | 2026-12-10 | Initial draft: remote-access platform assuming a central relay, admin/member roles and agents |
| **v0.2** | 2026-12-10 | **Rewritten from scratch.** The centralized v0.1 model is void. Replaced by a **peer-to-peer node–resource sharing model**: nodes self-identify with key pairs, trust is mutual, resources are granted per peer, and any node can relay signaling or data |
| **v0.3** | 2026-12-10 | Introduced the **trust circle (Circle)**: same-user is transitive and forms an equivalence class rather than an edge, plus circle management and member sync requirements. Relay borrowing opens by default to "two hops along the trust chain", with quotas and circuit breakers. Added §15 decision log |
| **v0.4** | 2026-12-11 | Circle joining is now **approval-free and instant**: circle-wide notification plus one-click removal by any member (removal is global). Removed nodes are blocklisted and re-joining needs all-member confirmation. Added join rate limiting; dropped the join-approval requirements |
| **v0.5** | 2026-12-11 | "Same user" is redefined as a **user cluster**: same-user nodes are instances of one subject, so besides full resource sharing they also share **management authority** (each may administer the others) and **social identity** (friendships propagate across the cluster). Circles are replaced by clusters; one cluster per node instead of several circles. Cluster authentication is explicitly deferred to v1.1 |
| **v0.6** | 2026-12-12 | Review feedback: added an optional **markerless transport profile** (P2) — frames carry no magic, version or algorithm id, are fixed-length and randomly padded, and algorithms are agreed by candidate set plus decrypt-and-verify. Also states that "no fingerprint" is not "censorship resistance", which stays an explicit non-goal |
| **v0.7** | 2026-12-12 | Follow-up: (1) frame length becomes **randomised padding within size classes**, with the length distribution required to be independent of the algorithm; (2) added **relationship keys** — each pair of nodes holds its own communication key pair, signed by the identity key, rotatable per relationship; (3) forward secrecy is explicitly provided by per-session ephemeral DH, not by static keys |
| **v0.8** | 2026-12-12 | Follow-up: **data frames and signalling frames are now treated differently** — data frames are not padded (their length is driven by the payload), only signalling frames get randomised size-class padding |

> ⚠️ Everything in v0.1 about "admins/members", "device enrollment codes" and "a central web console" is gone. Any remaining trace is a typo.

---

## 1. Background and problem

A person's computing is scattered: a laptop, a NAS at home, a dev box at work, a VPS whose only distinguishing feature is a public IP, a Raspberry Pi, a phone. Each machine has something someone else — or a future self — needs: storage, bandwidth, compute, an egress IP, a service that only listens on the LAN.

Stitching these together today happens at the *tool* level:

| Pain | Symptom |
| --- | --- |
| **P1 No common representation for resources** | Files via SMB/drive, services via frp, proxies via clash, shells via SSH — one integration per thing, none composable |
| **P2 All-or-nothing sharing** | Hand over a whole machine account, or write a script. No way to express "this directory, for two hours, read-only, to that person" |
| **P3 Topology dictated by tools** | A machine without a public IP can do almost nothing. A machine with one can only do what its software natively supports |
| **P4 Trust has no home** | Permissions live in `authorized_keys`, firewall rules and frp tokens. Revocation is never complete |
| **P5 A center is assumed** | Most options require a central server — which becomes both a single point of failure and a trust bottleneck |

The root problem: **capabilities between machines are not treated as first-class objects** that can be expressed, discovered, granted and composed.

## 2. Positioning

> **Draft, pending confirmation** (see §13 Q1)

> Remote Anything Anywhere turns every machine into a **node**: a node exposes its **resources** — public egress, proxy, port tunneling, signaling and data relay, file read/write, SSH, remote desktop, and more. Any resource can be shared, on demand and time-boxed, with any trusted node. Nodes belonging to the same person share everything, forming a private network with no center.

**Three value propositions**

1. **Resources are node capabilities** — you share "read access to this directory" or "tunneling for this port", not "a machine".
2. **Symmetric, no center** — every machine is both consumer and provider; whoever has a public IP can serve as a relay, no dedicated server role required.
3. **Trust grows from the edges** — key pairs prove identity, invite and confirmation codes establish mutual trust, and no third-party account system is involved.

**Side by side**

| | Conventional stacks | RAA |
| --- | --- | --- |
| Unit | Device / port | **Resource** |
| Grant | Machine account / token | **Resource × peer × time** |
| Topology | Client → server | **Peer mesh, multi-hop** |
| Identity | Central account | **Self-held key pair** |

## 3. Conceptual model

```
            ┌───────────────────┐              ┌───────────────────┐
            │      node A       │   L2 same    │      node B       │
            │     (laptop)      │◀════════════▶│       (NAS)       │
            │                   │   full share │                   │
            │  fs.list / fs.read│              │  fs.write         │
            │  svc.ssh          │              │  net.data (relay) │
            └─────────┬─────────┘              └─────────┬─────────┘
                      │                                  │
                      │         ┌────────────────────────┘
                      │         │   L1 trusted (per-resource grants)
                      ▼         ▼
            ┌─────────────────────────────────────┐
            │              node C                 │
            │            (public VPS)             │
            │  net.ip / net.proxy / net.signal    │
            └─────────────────────────────────────┘
```

### 3.1 Four primitives

| Primitive | Definition | Key point |
| --- | --- | --- |
| **Node** | A running RAA instance — the unit of addressing and trust | Self-generated key pair; `node_id` derived from the public key; a host may run several (one by default) |
| **Resource** | A capability a node exposes, with a type, parameters and policy | Smallest grantable unit; extensible types; independently toggleable |
| **Grant** | A **directed** relationship "A lets B use resource R" | Time-boxed, quota-limited, unilaterally revocable; same-user becomes full-share |
| **Tunnel** | A transport path between two nodes, direct or via relays | Multi-hop; end-to-end encrypted, relays cannot decrypt |

### 3.2 Trust levels

| Level | Name | Established by | Visible resources | Grants | Admin |
| --- | --- | --- | --- | --- | --- |
| **L0** | Stranger | — | None (resource existence must not be probeable) | None | None |
| **L1** | Friend | Invite code + confirmation-code match (**cluster-level relationship**, §3.3) | Resources marked "visible to peers" | Per resource | None |
| **L2** | Same user (same cluster) | Ticking "join my cluster" during pairing | Everything | Full share; new resources auto-inherited | **Yes**: may administer other nodes in the cluster |

### 3.3 User clusters (Cluster)

**Definition**: a "user" is represented by a **cluster** — a set of nodes controlled by one owner. Nodes in a cluster are not "trusted peers"; they are **instances of the same system**.

Because they are parts of one subject rather than two subjects who get along, three things are open by default:

| Dimension | Behaviour inside a cluster |
| --- | --- |
| **Resources** | Everything is available with **no grants at all**; resource types and instances added later are available automatically |
| **Administration** | Any member may administer the others: add or remove friends, toggle resources, change grants, remove members, read audit |
| **Social** | A friendship established by any member **applies to the whole cluster**: if A1 befriends X, A2 is friends with X without pairing |

**Rules**

| # | Rule |
| --- | --- |
| R1 | A node belongs to **exactly one cluster**; a single-machine user is a cluster of one, so there is no special case |
| R2 | A cluster has its own `cluster_id`; members hold a cluster signature so a peer can verify "this node belongs to that cluster" |
| R3 | Joining takes effect immediately, with no approval; once applied it is broadcast and every member is notified |
| R4 | The notification must carry the **blast radius**: who added whom, and that the newcomer gains all resources **and administrative authority**; it cannot be muted |
| R5 | Removal is cluster-level, immediate, and the removed node's cluster credentials are invalidated at once |
| R6 | Cluster changes must be **broadcast and notified** to all members; offline members catch up on reconnect |
| R7 | The member table is **eventually consistent**; on conflict, **removal wins** |
| R8 | A removed node goes on the cluster **blocklist**; **re-adding requires all-cluster confirmation** — the only high-friction operation |
| R9 | Join operations are **rate-limited** (5 per node per hour by default) |
| R10 | **Friendships are cluster-level**: a peer may be a single node or another cluster; clusters that befriend each other **fully interconnect** |
| R11 | Removing a friend applies to the whole cluster and any member may do it |
| R12 | Every administrative action must record **which node executed it**, never merely "the cluster" |

**Why no approval on join but all-cluster confirmation on re-join?** A mistaken join can be undone with one click, so the cost is bounded. "You kick me, I add you back" never ends. Everyday operations should be smooth; exceptions should be heavy.

**Risk that must be stated plainly — an order of magnitude worse than v0.4**

> In v0.4, L2 meant sharing resources. It now also carries administrative authority and social propagation, so **compromising any single node means taking over the whole cluster** — not just exposing resources, but deciding who gets to be a friend and who gets kicked out.
>
> v1 has only four mitigations: instant notification, blast-radius disclosure, one-click removal, and credential invalidation on removal.
>
> **That is not enough, and we should say so.** **v1.1 adds cluster authentication**: adding friends, removing members and changing grants will require a second factor. Until then, treat a cluster as something to run only on devices you fully trust.

### 3.4 Boundary notes

- Same-user is **no longer a simple collapse of L1**: beyond "all grants", it adds administrative authority and social propagation. It is a merge of three things and must be modelled on its own. The v0.4 phrasing "same-user = a collapse into full grants" is void.
- Directed grants over mutual trust: trust is mutual (both sides confirm each other's key), but "who may use what of mine" is still each side's own decision.

## 4. Glossary

| Term | Meaning |
| --- | --- |
| **node** | One running RAA instance |
| **node_id** | Short unique identifier derived from the public key; stable and globally unique |
| **resource** | A single capability a node offers |
| **manifest** | The structured list of resources a node declares |
| **grant** | A directed authorization: a peer may use a resource |
| **peer** | Another node with an established mutual trust link; friendships are held per **cluster** |
| **cluster** | A set of nodes under one owner — the actual carrier of "same user" |
| **cluster_id** | Cluster identity, used to prove a node's membership to peers |
| **admin authority** | A member's right to administer other nodes in the cluster: add/remove friends, toggle resources, change grants, remove members |
| **SAS** | Short confirmation code computed independently by both sides; must match to proceed (anti-MITM) |
| **tunnel** | An encrypted transport path between two nodes |
| **relay** | A node forwarding signaling or data on behalf of others |
| **signaling** | Address exchange and control messages needed to establish a direct connection |
| **hop** | An intermediate node in the path; direct connections have 0 hops |
| **L0/L1/L2** | See §3 trust levels |

## 5. Roles and scale

### 5.1 Roles

There are **no admins or members** in this model. **A cluster is flat**: there is no primary node, and any member acts for the same user.

| Viewpoint | Description |
| --- | --- |
| **Cluster member** | A node of the same user. Shares resources, administrative authority and social identity (flat in v1, no tiers) |
| **Friend** | Another cluster (or one of its nodes). Per-resource grants, no administrative authority |
| **Resource provider / consumer** | Every node is both |

A single node is often both provider and consumer; any cluster member may act on behalf of the whole cluster.

### 5.2 Scale assumptions

| Dimension | Assumption |
| --- | --- |
| Members per cluster | 1–10 (typically 2–4) |
| Friends per cluster | 5–50 |
| Active grants per node | 10–200 |
| Concurrent tunnels | 1–20 |
| Nodes in the network | No global upper bound (no global view exists) |

## 6. Scope

### 6.1 Required in v1

| # | Capability |
| --- | --- |
| 1 | Node identity: key pair generation, node_id derivation, encrypted backup and restore |
| 2 | Mutual trust: invite and confirmation codes, revocation |
| 3 | User clusters: resources, administration and social identity all shared; friend propagation; join and removal; member sync and conflict handling |
| 4 | Cluster administration: members may administer each other, and every action traces back to a specific node |
| 5 | Resource model: registration, manifest, visibility, toggling |
| 6 | Grants: per-resource, per-peer, time-boxed, same-user full share |
| 7 | Connectivity: direct first, hole punching, relay fallback, reconnect |
| 8 | Relaying: signaling and data, toggleable, rate-limited, with quotas and circuit breakers |
| 9 | Built-in resources: file read/write, SSH, port tunneling, proxy, public egress |
| 10 | Local console: node status, peers, cluster members, resources, grants, tunnels, logs |

### 6.2 Non-goals (explicitly out of v1)

| Non-goal | Rationale |
| --- | --- |
| Central account service / global directory | Contradicts the no-center premise |
| Public discovery / DHT | Manual address entry first, with LAN broadcast as a fallback (see §13 Q5) |
| Windows / macOS nodes | **Linux first**; cross-platform comes later |
| Mobile | Same |
| Multiple users sharing a machine | One owner per node; no shared tenancy |
| Billing / tokens / incentives | Relaying is helping a friend, not an economy |
| General VPN / global routing | Only minimal, per-resource exposure |
| File synchronization | Access only, never sync |
| **Relaying for arbitrary strangers** | v1's multi-hop ceiling is **two hops along the trust chain** (a friend of a friend). Anything wider depends on a discovery mechanism, see §6.3 |
| **Censorship resistance / DPI circumvention** | The transport can avoid a matchable protocol fingerprint (FR-NET-10/11), but it does **not** promise to evade active probing or blocking. That is a different order of effort and risk, and would need its own project (Q19) |

> On "open relaying": v1 already solves "two NATed machines connect through a third" — that needs no discovery.
> Genuinely open relaying requires knowing which nodes exist, otherwise there is nothing to route through, so it ships with discovery in v2.

### 6.3 Candidates for later releases

- LAN broadcast discovery and QR-code joining
- Node discovery protocol + relaying for arbitrary nodes (with reputation and quotas)
- Cross-platform nodes (Windows / macOS)
- Third-party resource types (plugin mechanism)
- Connection quality dashboard (hole-punch rate, hop distribution)
- Request-and-approve flow for resources

## 7. Functional requirements

**Priority definitions**

| Level | Meaning | Delivery expectation |
| --- | --- | --- |
| **P0 / MUST** | The product does not exist without it | Required for v1 |
| **P1 / SHOULD** | Strongly affects usability | Aim for v1, may slip to v1.x |
| **P2 / COULD** | Nice to have | Safe to defer |

### 7.1 Node identity and lifecycle (FR-ID)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-ID-01 | Generate an **asymmetric key pair** automatically on first start, no user interaction | P0 | node_id available right after first boot with zero prompts |
| FR-ID-02 | `node_id` is derived from the public key; stable and globally unique | P0 | Same key always yields the same id; new key yields a new id |
| FR-ID-03 | The private key stays local, **never exportable as plaintext**, never logged | P0 | No private key material in logs, UI or APIs |
| FR-ID-04 | **Encrypted backup and restore** (identity + trust links + grants) | P0 | Backup is useless without its key; a restored node keeps its node_id |
| FR-ID-05 | Human-readable **alias**, not part of identity | P1 | Renaming never affects trust or grants |
| FR-ID-06 | Multiple node instances per host (separate data dirs and ports) | P2 | Two instances run side by side without interference |
| FR-ID-07 | Identity destruction: a node can retire its own key | P1 | Peers are told on next contact and trust links invalidate |

### 7.2 Mutual trust and clusters (FR-TR)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-TR-01 | The initiator generates an **invite code** containing node_id, reachable address, a one-time nonce and an expiry | P0 | Valid 30 minutes by default, single use |
| FR-TR-02 | The other side enters the code and a connection is attempted; both enter the confirmation phase | P0 | Confirmation codes appear on both sides within 10 s |
| FR-TR-03 | **Mutual confirmation**: both sides display the same short code and a human must verify a match before a relationship is created | P0 | A mismatch forces rejection; either side cancelling aborts |
| FR-TR-04 | Confirmation codes must resist MITM: computed independently, a man in the middle cannot make both codes equal | P0 | Replaying or substituting a key makes the two codes differ |
| FR-TR-05 | Pairing offers two relationships: **join my cluster** (same user) or **add as friend** (cross-cluster); their behaviour differs completely | P0 | A relationship never changes implicitly; changes are explicit and audited |
| FR-TR-06 | On success, persist the peer's node_id, public key and last known address | P0 | A peer that changes address is still recognized by identity |
| FR-TR-07 | Relationships can be **revoked**; revoking a friend affects only that peer, never cluster members | P0 | No new tunnel can be established within 30 s |
| FR-TR-08 | Untrusted nodes may only attempt a handshake; they must not learn anything about resources | P0 | Resource requests are rejected without leaking resource names |
| FR-TR-09 | Local alias and notes for a peer | P1 | Display-only |
| FR-TR-10 | A node belongs to **exactly one cluster**; a single-machine user is a cluster of one | P0 | No "cluster-less" state exists |
| FR-TR-11 | A cluster has a `cluster_id`; members hold a cluster signature that peers can verify | P0 | Nodes with forged membership are rejected |
| FR-TR-12 | Members **trust each other automatically**, no pairwise pairing | P0 | A new member appears in the others' peer lists |
| FR-TR-13 | **Friendships propagate cluster-wide**: once any member befriends X, every other member becomes friends with X | P0 | No manual sync; propagation completes within 30 s |
| FR-TR-14 | Removing a friend applies to the **whole cluster**; any member may do it | P0 | The whole cluster drops X within 30 s |
| FR-TR-15 | Joining a cluster **takes effect immediately**, with no approval; the event is broadcast to everyone | P0 | Within 10 s every member — including offline ones on reconnect — sees it |
| FR-TR-16 | The join notification must carry the **blast radius**: who initiated it, and that the node gains all resources **and administrative authority** | P0 | Content matches what took effect; cannot be muted |
| FR-TR-17 | Any member may **remove** a member; removal is immediate cluster-wide and invalidates the removed node's credentials | P0 | Within 30 s it can no longer act with cluster identity |
| FR-TR-18 | Removed nodes go on the cluster **blocklist**; **re-adding requires all-cluster confirmation** | P0 | No member can re-add a blocklisted node without every member confirming |
| FR-TR-19 | The member table is **eventually consistent**; on conflict, **removal wins** | P1 | Inconsistent states resolve to removal, with an alert |
| FR-TR-20 | Join operations are **rate-limited** (5 per node per hour by default) | P1 | Excess requests are refused and alerted |
| FR-TR-21 | When the peer is a cluster, the two clusters **fully interconnect** (members connect pairwise) without per-pair pairing | P1 | Any two members can eventually communicate |
| FR-TR-22 | When a relationship is created (friend or cluster join), each side generates a **relationship key** and exchanges public halves, signed by the identity key | P1 | Keys without a valid signature are rejected; every pair has a distinct key |
| FR-TR-23 | Relationship keys are **rotatable**, affecting only that peer | P1 | The old key stops working; other relationships are unaffected |

### 7.3 Resource model and manifest (FR-RS)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-RS-01 | A resource has `type`, unique `id`, `params`, `status`, `visibility`, `policy` | P0 | Resource ids unique within a node |
| FR-RS-02 | Resources are extensible **by type**; built-ins in §7.7 | P0 | Adding a type requires no change to grant or tunnel logic |
| FR-RS-03 | **Visibility** has three levels: public-to-peers / grant-only / hidden | P0 | Hidden resources appear in no peer's manifest |
| FR-RS-04 | Resources toggle on and off independently, effective immediately | P0 | Disabled resources return an explicit "unavailable" error |
| FR-RS-05 | **Health checks**: unavailable resources report a concrete cause, not just a timeout | P0 | Port not listening / path missing yield specific errors |
| FR-RS-06 | Manifests are filtered per peer (same-user sees all, L1 sees visible only) | P0 | The same node returns different manifests to different peers |
| FR-RS-07 | Usage accounting: calls, traffic, concurrency | P1 | Viewable per resource and per peer |
| FR-RS-08 | Third-party resource type extension point (type name, param schema, permission semantics) | P2 | External programs mount as resources without core changes |

### 7.4 Grants (FR-GR)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-GR-01 | Grant per **resource × peer**, multiple at once | P0 | Effective immediately |
| FR-GR-02 | Grants can carry an **expiry** | P0 | Rejected after expiry with no manual cleanup |
| FR-GR-03 | Grants can carry **quotas**: traffic, call count, concurrency | P1 | Exceeding a quota returns which quota was hit |
| FR-GR-04 | Same cluster (L2) defaults to **full share**; new resources **and new members** are auto-inherited | P0 | Adding a resource or a member requires no action from anyone |
| FR-GR-05 | Cluster sharing can be **closed per resource** (exception list, local to this node) | P1 | Excluded resources are invisible even to cluster members |
| FR-GR-06 | Either side can **unilaterally revoke**, effective immediately | P0 | Effective within 30 s |
| FR-GR-07 | **Grant overview**: what I gave whom, what I received from whom, on one screen | P0 | Both directions viewable and revocable |
| FR-GR-08 | Peers can **request** a resource; the owner approves | P2 | Requests and approvals are logged locally |

### 7.5 Connectivity and tunnels (FR-NET)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-NET-01 | **Direct connection** when an address is reachable (same LAN / public IP) | P0 | Direct setup on a LAN < 2 s |
| FR-NET-02 | When direct fails, exchange addresses via a trusted node and attempt **hole punching** | P0 | ≥ 60% success on typical home NAT (excluding symmetric NAT) |
| FR-NET-03 | **Automatic fallback** to data relay when punching fails | P0 | Completed within 5 s, no user action |
| FR-NET-04 | Connection state is **visible**: direct/relayed, hops, latency, bandwidth | P0 | The current path is always inspectable |
| FR-NET-05 | Peers **auto-update** when an address changes (roaming, DHCP, reboot) | P0 | Reachability restored within 5 minutes |
| FR-NET-06 | End-to-end encryption; **relays cannot decrypt** payloads | P0 | Handing a relay's logs and captures to a third party reveals nothing |
| FR-NET-07 | Reconnect after brief interruptions without dropping the session | P1 | Recovers within 30 s |
| FR-NET-08 | Try multiple candidate addresses in parallel, pick the lowest latency | P1 | Relays are used only when direct is not possible |
| FR-NET-09 | Keepalive and half-open detection | P1 | A crashed peer is detected within 60 s |
| FR-NET-10 | Optional **markerless transport profile**: frames carry no magic, version or algorithm id; **signalling frames** draw their length at random from size classes, data frames are not padded | P2 | Captures reveal nothing about the algorithm; the signalling length distribution is independent of it |
| FR-NET-12 | **Forward secrecy**: every session key must be derived with a fresh ephemeral DH contribution | P1 | Leaking a static key cannot decrypt past sessions |
| FR-NET-11 | Algorithm agreement is **never negotiated in the clear**: both sides use a candidate set plus decrypt-and-verify | P2 | No algorithm field exists on the wire; both sides can independently verify the outcome |

### 7.6 Relaying and multi-hop (FR-RLY)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-RLY-01 | Any node can act as a **signaling relay**, toggleable | P0 | Disabled nodes accept no signaling forwards |
| FR-RLY-02 | Any node can act as a **data relay**, toggleable | P0 | Disabling gracefully closes existing relayed tunnels |
| FR-RLY-03 | Relays can **rate-limit and cap volume**, per peer and globally | P1 | Limits refuse new tunnels or throttle; behavior configurable |
| FR-RLY-04 | **Multi-hop**: A reaches C via B without B terminating encryption | P1 | Capturing at B reveals nothing about A↔C |
| FR-RLY-05 | **Loop prevention** in multi-hop | P0 | A constructed loop fails rather than forwarding forever |
| FR-RLY-06 | Relay scope has four tiers: **own cluster / friends only / two hops along the trust chain (default) / any node (v2)** | P0 | Out-of-scope requests are refused and logged |
| FR-RLY-07 | **Two-hop borrowing ships with default quotas**: concurrent tunnels, bandwidth, per-session volume | P0 | A new node is safe out of the box without configuration |
| FR-RLY-08 | **Circuit breaker**: traffic spikes, high failure rates or concurrency overruns pause that relay path and raise an alert | P0 | Disconnects within 10 s; similar requests refused during cooldown |
| FR-RLY-09 | Global **panic switch** to stop relaying | P0 | Relayed traffic stops immediately; direct tunnels unaffected |
| FR-RLY-10 | Relays must **not persist** forwarded content and cannot decrypt it | P0 | No payload ever hits disk |
| FR-RLY-11 | Relay usage accounting (how much for whom) | P1 | Aggregated per peer |

### 7.7 Built-in resource types (FR-R)

| Type | Key | Description | Key params | Acceptance | Pri |
| --- | --- | --- | --- | --- | --- |
| Public egress | `net.ip` | Let a peer reach the internet through this node's public IP | Port range, protocol | Peer's observed egress IP is this node's | P1 |
| Network proxy | `net.proxy` | This node acts as a SOCKS5 / HTTP proxy | Protocol, auth required | Peer browses successfully through it | P1 |
| Port tunneling | `net.tunnel` | Expose a port to a specific peer | Local port, TTL | Peer reaches the service behind the port | P0 |
| Signaling relay | `net.signal` | Exchange connection info between two nodes | Concurrency cap | Both sides complete punching or fallback via it | P0 |
| Data relay | `net.data` | Forward encrypted streams between two nodes | Rate, volume caps | Traffic flows and is undecryptable at the relay | P0 |
| File listing | `fs.list` | List a root directory | Root path, hidden files | Peer lists it; out-of-root paths rejected | P0 |
| File read | `fs.read` | Read file contents | Root, per-file size cap | Peer downloads; traversal rejected | P0 |
| File write | `fs.write` | Write / overwrite / delete | Root, quota | Peer uploads; out-of-root rejected | P1 |
| SSH | `svc.ssh` | Forward to local sshd, or an embedded web terminal | Target, allowed auth | Peer signs in; session auditable | P0 |
| Remote desktop | `svc.rdp` | Forward VNC/RDP, or embedded frame streaming | Target, read-only/controllable | Peer sees the screen | P2 |
| Friends list | `social.friends` | Expose this node's trusted peer list | Visible fields (node_id and alias by default) | Peer sees the list but **not addresses or keys** | P2 |

> Every file resource must enforce **path traversal protection**; every service resource must enforce **source validation** (only traffic from an authorized tunnel). These are acceptance criteria, not suggestions.

### 7.8 Local console (FR-UI)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-UI-01 | Each node ships a local web console listening on **127.0.0.1 only** | P0 | Unreachable from other machines |
| FR-UI-02 | Overview: identity, online peers, active tunnels, resource usage | P0 | One screen shows "who am I talking to, over what path" |
| FR-UI-03 | Pages for identity, peers, cluster members, resources, grants, tunnels, logs | P0 | Every object is CRUD-able |
| FR-UI-04 | Pairing wizard: generate invite / enter invite / compare confirmation / choose join-cluster or add-friend | P0 | Two steps, confirmation code prominent |
| FR-UI-05 | Tunnel view: live path (A → B → C), latency, traffic | P1 | Multi-hop paths visualized |
| FR-UI-06 | UI language: Chinese / English | P2 | Switchable, defaults to browser locale |
| FR-UI-07 | Dark theme | P2 | Follows system preference |
| FR-UI-08 | Cluster page: members, cluster identity, **recent joins (who added whom)**, one-click removal, blocklist management | P0 | Join records must show aliases, the initiator and whether you paired directly — not bare node_ids |
| FR-UI-10 | Friends page **aggregates by peer cluster** and expands to per-node instances and tunnels | P0 | One visual friend per user, not one per machine |
| FR-UI-11 | Remote administration view: clearly marks "you are administering another node", visually distinct from local actions | P0 | Every admin screen shows the owning node to prevent mistakes |
| FR-UI-09 | Relay status page: current quotas, usage, breaker state | P1 | One-click reset after a trip |

### 7.9 Audit and observability (FR-AUD)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-AUD-01 | Record: relationship created/revoked, grant changes, resource toggles, tunnel open/close, resource access | P0 | Each entry has time, peer node_id, resource, outcome |
| FR-AUD-06 | Record **in-cluster administrative actions**: which node did what on behalf of whom | P0 | Must reconstruct events like "A2 removed friend X on A1's behalf" |
| FR-AUD-07 | Record cluster membership and blocklist changes | P0 | Join / removal / block / unblock all traceable |
| FR-AUD-02 | Append-only local logs, configurable retention (30 days default) | P0 | No UI path deletes a single entry |
| FR-AUD-03 | Failed access attempts are logged with the rejection reason | P0 | Unauthorized attempts are traceable |
| FR-AUD-04 | Export logs to a file | P1 | Filter by time range |
| FR-AUD-05 | Base metrics: tunnels, throughput, hole-punch success rate, average hops | P1 | Visible in the console |

### 7.10 Cluster administration (FR-ADM)

> The concrete boundary of "administrative authority". It is far more dangerous than resource sharing, so every item demands traceability.

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-ADM-01 | Any member may view other members' resource manifests, friends, grants and audit | P0 | Read-only; private keys never exposed |
| FR-ADM-02 | Any member may add/remove friends, toggle resources and change grants on another member's behalf | P0 | Effective immediately and broadcast cluster-wide |
| FR-ADM-03 | Any member may remove a cluster member (including blocklist management) | P0 | Consistent with FR-TR-17 |
| FR-ADM-04 | Every administrative action records **which node executed it** and is broadcast cluster-wide | P0 | Audit shows "executed by A2" |
| FR-ADM-05 | Administrative actions must be **visually distinct** from local ones and show the target node | P0 | Mis-operation rate is measurable |
| FR-ADM-06 | Sensitive admin actions (add friend, remove member, change grant) require confirmation | P1 | v1 at minimum a local confirmation |
| FR-ADM-07 | **Cluster authentication**: sensitive actions require a passphrase / TOTP / device cross-signature | P2 | Planned for v1.1, see §12 |

## 8. Non-functional requirements

### 8.1 Security (SEC)

| ID | Requirement | Pri |
| --- | --- | --- |
| SEC-01 | Minimal permissions on key files; no plaintext export via UI or API | P0 |
| SEC-02 | The confirmation-code mechanism must resist MITM (independent computation, human-comparable result) | P0 |
| SEC-03 | Deny by default: ungranted resources are unreachable; untrusted nodes cannot see manifests | P0 |
| SEC-04 | Local console defends against CSRF and isolates other local user processes (localhost alone is not enough) | P0 |
| SEC-05 | File resources normalize and validate paths; symlinks must not escape the root | P0 |
| SEC-06 | Resource access validates the source grant — knowing an address is never sufficient | P0 |
| SEC-07 | Revocation and disabling take effect within 30 s, including established tunnels | P0 |
| SEC-08 | Sensitive actions (revoke trust, retire identity, open public egress) require confirmation | P0 |
| SEC-09 | Minimize metadata visible to relays (no file contents, no terminal output) | P1 |
| SEC-10 | Dependency scanning; high severity fixed within 7 days | P1 |
| SEC-11 | DoS resistance: per-peer limits on concurrent tunnels and request rate | P1 |
| SEC-12 | **Join messages must be signed** and unforgeable; a forged join is rejected by the whole cluster | P0 |
| SEC-13 | Join **notifications cannot be muted or silenced**; they must name the initiator and the blast radius | P0 |
| SEC-14 | Relay quotas and breakers must have **secure defaults** — an unconfigured node must not become a public exit | P0 |
| SEC-15 | A removed node gets an explicit rejection on reconnect and cannot reuse cached credentials | P0 |
| SEC-16 | Member-table changes resist replay: sequence numbers plus validity windows | P1 |
| SEC-17 | The blocklist must survive restarts and backup/restore | P0 |
| SEC-18 | **Administrative authority cannot be delegated**: a node outside the cluster never gains admin rights over its members | P0 |
| SEC-19 | Every administrative action traces to the specific executing node; none is anonymous | P0 |
| SEC-20 | Receiving an administrative action that the local node did not expect must raise a prominent alert (the first signal of takeover) | P0 |
| SEC-21 | **Cluster second factor** (passphrase / TOTP / device cross-signature) protecting add-friend, remove-member and grant changes | P2 (v1.1) |

### 8.2 Performance (PERF)

| ID | Requirement | Target |
| --- | --- | --- |
| PERF-01 | Direct connection setup (LAN, P95) | < 2 s |
| PERF-02 | Hole punch plus fallback, end to end (P95) | < 5 s |
| PERF-03 | File throughput (1 GbE direct) | ≥ 50 MB/s |
| PERF-04 | Added latency from proxying/forwarding | < 5 ms |
| PERF-05 | Tunnels maintained per node | ≥ 50 |
| PERF-06 | Local console first paint | < 1 s |
| PERF-07 | Idle CPU usage | < 1% |
| PERF-08 | Resident memory | < 100 MB |

### 8.3 Reliability (REL)

| ID | Requirement | Target |
| --- | --- | --- |
| REL-01 | Reconnect after network jitter | Within 30 s |
| REL-02 | A relay going down does not disturb established direct tunnels | Yes |
| REL-03 | Identity, trust links and grants survive process restarts | Yes |
| REL-04 | Resource failures return explicit errors instead of hanging | Yes |
| REL-05 | No silent data corruption; integrity verifiable | Yes |

### 8.4 Compatibility and operability (COMP / OPS)

| ID | Requirement |
| --- | --- |
| COMP-01 | Linux first: x86_64 and arm64, mainstream distributions and containers |
| COMP-02 | Console: last two major versions of Chrome / Edge / Safari / Firefox |
| COMP-03 | On headless servers, file and SSH resources work; desktop degrades with a clear message |
| OPS-01 | Single binary plus an optional container image; install to working in ≤ 5 min |
| OPS-02 | Documented config and data directories; backup/restore procedure |
| OPS-03 | Upgrades preserve trust links and grants |
| OPS-04 | Structured logs, ingestable by common collectors |

### 8.5 Privacy (PRIV)

| ID | Requirement |
| --- | --- |
| PRIV-01 | Data stays local by default; it leaves only when a grant is exercised toward a specific peer |
| PRIV-02 | The friends-list resource exposes node_id and alias only — never addresses, keys or online state |
| PRIV-03 | Relays must not persist forwarded content |
| PRIV-04 | No telemetry; any reporting must be explicitly enabled |

## 9. User journeys

### A. Connect your laptop to your NAS (same user, full share)

1. Start a node on the NAS and on the laptop; both generate identities.
2. The NAS produces an invite code → the laptop enters it → both show `7KQ-2M3` → the human confirms they match.
3. Tick "join my cluster" to add it to your cluster.
4. The laptop immediately sees `fs.list`, `fs.read`, `fs.write`; resources added to the NAS later appear automatically.

**Expected**: zero to working in under 3 minutes, one code typed in total.

### B. Give a friend a time-boxed SSH

1. A friend requests SSH (or I grant it proactively).
2. I select `svc.ssh`, 2-hour expiry, concurrency 1.
3. The entry appears on their side instantly; the tunnel shows "direct" or "via B".
4. Two hours later the entry disappears; my log holds the full record.

**Expected**: no config files or firewall edits; expiry is hard.

### C. Borrow a friend's VPS as an exit

1. A friend grants `net.proxy` on their VPS.
2. I enable the resource; local apps point at a local proxy port.
3. My egress IP is the VPS's public IP.
4. When the quota runs out or the grant expires, the proxy stops working.

**Expected**: no VPS credentials handed over; I see nothing else on that machine.

### D. Both sides behind NAT, relay through a third node

1. A and C are both behind home NAT; punching fails.
2. Both trust B, which has a public IP and the default "two hops along the trust chain" relay scope.
3. B relays `net.data`; A ↔ B ↔ C forms a two-hop tunnel.
4. The console shows path `A → B → C`, RTT and throughput.

**Expected**: capturing at B reveals nothing about A↔C; B can stop relaying without disturbing direct sessions elsewhere.

### E. Revocation and machine replacement

1. A friend's node is suspected compromised → I revoke friendship → it loses access within 30 s.
2. If it was a cluster member, it is **removed from the cluster**, and the whole cluster drops it — not just me.
3. I replace my laptop → restore from an encrypted backup → node_id is unchanged and peers need no re-pairing.

**Expected**: revocation is one click and verifiable; restore is invisible to peers.

### F. Adding a third device to a cluster

1. A1 and A2 are already in the cluster `home`; C is A1's new laptop.
2. A1 pairs with C and ticks "join my cluster".
3. C immediately becomes a member, gaining all of A1's and A2's resources **and administrative authority**; A1 and A2 gain C's.
4. Everyone is notified: "A1 added C to home; C will gain your resources and admin rights", with C's alias.
5. A2 decides this is wrong and removes C in one click — the whole cluster drops it, credentials die at once, and it lands on the blocklist.
6. If A1 later wants C back, the whole cluster must confirm.

**Expected**: C paired once and is in the same cluster as A1 and A2; joining has no approval friction, yet any member can stop the bleeding in seconds.

### G. One friend, visible to the whole cluster

1. A2 pairs with a friend X, creating a friendship.
2. The friendship **propagates** to the cluster: A1 sees X as a friend without pairing.
3. A1 and A2 each decide independently what to grant X.
4. C, joining later, also inherits the friendship with X.

**Expected**: adding a friend is a cluster-level act, but "what X may use" stays each node's own decision.

### H. Relay abuse

1. I let my VPS relay two hops, with defaults: 8 concurrent, 10 Mbps per peer, 50 GB/day.
2. One day traffic triples and failures spike.
3. The breaker trips: that path disconnects within 10 s, the console turns red, requests are refused during cooldown.
4. I check the accounting, find it was a friend's backup job, raise the quota and reset.

**Expected**: the default configuration never turns this VPS into a public exit; problems come with evidence, a switch and a way back.

### I. A cluster member is compromised

1. My old laptop A3 is taken over by malware.
2. The attacker uses it to add a stranger as a friend and tries to grant them everything.
3. I (on A1) get two pushes: "A3 added friend Y", "A3 changed a grant" — plus an anomaly on A3's identity.
4. I remove A3 from A1 in one click — its credentials die instantly and it can no longer act for the cluster.
5. I check the audit and confirm the attacker got only those two actions done.

**Expected**: until v1.1 cluster authentication ships, this is the only reliable stop-loss path, so it must be fast and loud.

## 10. Constraints and assumptions## 10. Constraints and assumptions

| Type | Content |
| --- | --- |
| **Technical constraint (decided)** | Frontend + backend split; backend in **Go**; **first platform is Linux** |
| Constraint | Pairing and communication must work with no central server (a relay is an optional peer capability, not infrastructure) |
| Constraint | Target machines allow a resident background process; file and SSH resources need no root, port tunneling and network resources may need extra privileges |
| Constraint | Not guaranteed on networks that block all outbound traffic |
| Assumption | Users are comfortable with a shell and can obtain one on each machine |
| Assumption | At least one peer is topologically reachable (manual address entry suffices) |
| Assumption | v1 users are "my own devices plus a few friends", not a stranger network |
| **Trade-off accepted** | Same-user means a cluster sharing **resources, administrative authority and social identity**. That is deliberate: one person's devices should behave like one system. The price is that compromising any member means taking over the cluster — far worse than v0.4's "resources only", which is why v1.1 must add authentication |
| **Trade-off accepted** | Joining has no approval step, so a **window** exists between a join taking effect and someone noticing. That window is an explicitly accepted risk, compressed by conspicuous notifications, never eliminated by approval friction |
| **Trade-off accepted** | The member table is only **eventually consistent**; there is no global authority. Conflicts resolve to removal: share too little for a while rather than share too much for a second |
| **Trade-off accepted** | Cluster administration is **flat** in v1: no admin-vs-member split and no read-only members. Tiers arrive with authentication in v1.1 |

## 11. Success metrics

| Metric | Target |
| --- | --- |
| Two new machines, install to seeing each other's resources | ≤ 3 min |
| Pairing success (invite + confirmation flow) | ≥ 95% |
| Direct setup on LAN | < 2 s |
| Hole-punch success (home NAT) | ≥ 60% |
| Fallback to relay, end to end | < 5 s |
| Data a relay can decrypt | 0 |
| Residual access after revocation | 0 (within 30 s) |
| Join notification delivery | ≥ 99% |
| Abnormal join to removal | < 5 min (with someone online) |
| Administrative actions traceable | 100% (each resolves to the executing node) |
| New device to fully connected within a cluster | ≤ 1 min |
| Circuit-breaker false positives | < 1% (normal use is not punished) |
| Tools running side by side | From 4 down to 1 |

## 12. Suggested milestones

> Order confirmed (§15 D6).

| Version | Theme | Content |
| --- | --- | --- |
| v0.1 | Connects | Identity + mutual trust + manual addresses + direct tunnels + resource skeleton |
| v0.2 | Shares | File resources (list/read/write) + grants and expiry + local console + **clusters** |
| v0.3 | Reaches | Port tunneling + SSH + hole punching + relay |
| v0.4 | Borrows | Two-hop forwarding + proxy / public egress + quotas and breakers |
| v1.0 | Ships | Backup/restore, logging, stability, docs, arm64 |
| **v1.1** | Trusts | **Cluster second factor** (passphrase / TOTP / device cross-signature) for add-friend, remove-member and grant changes |

## 13. Open questions

> Decided items live in §15; only open ones remain here.

| # | Question | Impact |
| --- | --- | --- |
| Q1 | Is the §2 positioning draft acceptable? | README and external messaging |
| Q3 | Invite code form: long string / QR code / both? Default validity? | Pairing UX |
| Q5 | Does v1 include **LAN broadcast discovery**, or manual addresses only? | First-run experience |
| Q7 | Default manifest visibility: everything visible once trusted, or hidden with opt-in? | Privacy defaults |
| Q8 | File resource granularity: directory roots, or individual files? | Grant model complexity |
| Q9 | `svc.ssh` form: forward a port for a native SSH client, or an embedded web terminal? | Whether a terminal renderer is needed |
| Q10 | Is `svc.rdp` in v1, or deferred? | Effort |
| Q12 | Key algorithm and node_id encoding (e.g. Ed25519 + base32 first 12 chars)? | Identifier readability |
| Q13 | Open-source license (MIT / Apache-2.0 / AGPL-3.0)? | Commercial boundary |
| Q14 | Is "all-cluster confirmation to re-add a blocklisted node" too heavy? Alternative: only the remover must agree, or a 7-day cooldown lifts the block automatically | Recovery cost after a mistaken removal |
| Q16 | Are **multiple clusters** needed (e.g. separating "personal" from "work")? The current design allows exactly one cluster per node | Data model and UI |
| Q17 | What form should cluster authentication take (shared passphrase / TOTP / device cross-signature / hardware key), and is v1.1 soon enough? | Security strength vs effort |
| Q18 | Should there be a **read-only member** tier (can see, cannot change)? | Whether administration needs tiers |
| Q19 | Should **censorship resistance** become a product goal? Today we only do "no fingerprint", not "no blocking" | Whether to start a separate effort, and where the risk boundary sits |

## 14. MoSCoW summary

| Category | Items |
| --- | --- |
| **Must (P0)** | Identity and node_id, encrypted backup, invite + confirmation pairing, **clusters (resources/administration/social triple + instant join + notification and blast radius + credential invalidation on removal + blocklist)**, **cluster-wide friend propagation**, traceable administration, resource model and visibility, per-resource grants with expiry, grant overview, direct connect, hole punching and fallback, signaling and data relay, **quotas and circuit breakers**, loop prevention, E2EE, file list/read, SSH, port tunneling, local console, audit, path traversal and source validation |
| **Should (P1)** | File write, finer quotas, usage accounting, more than two hops, relay scope policy, reconnect, multi-address selection, health checks, log export, metrics, alias, identity retirement, cluster member view, aggregated friends view, confirmation for sensitive admin actions, **relationship keys and forward secrecy** |
| **Could (P2)** | Remote desktop, friends-list resource, request/approve flow, third-party resource types, multi-instance, themes and i18n, QR / LAN discovery, **cluster authentication (v1.1)**, read-only member tier, **markerless transport profile** |
| **Won't (v1)** | Central accounts, public discovery, relaying for arbitrary strangers, Windows/macOS, mobile, multi-user hosts, billing/incentives, general VPN, file sync |

## 15. Decision log

> Confirmed decisions are frozen here to stop them from being re-litigated. Changes append a new row; history is never rewritten.

| # | Decision | Date | Notes |
| --- | --- | --- | --- |
| D1 | **A node is a running RAA instance** (reading A); a host may run several, one by default | 2026-12-10 | Rules out "any software is a node" |
| D2 | Identity is a **locally generated key pair**; `node_id` is derived from the public key; no account system | 2026-12-10 | Algorithm TBD (Q12) |
| D3 | Mutual trust is established with **invite + confirmation codes** | 2026-12-10 | Anti-MITM is mandatory |
| D4 | Bootstrap: **manual address entry in v1**; LAN broadcast and QR later | 2026-12-10 | |
| D5 | **Same-user is transitive**: A–B in a circle plus C makes all three same-user. Implemented as a Circle equivalence class | 2026-12-10 | Refined by D10: "circle" is now "cluster" |
| D6 | Milestone order: connects → shares → reaches → borrows → ships | 2026-12-10 | See §12 |
| D7 | **Multi-hop borrowing must be open**, otherwise the product is pointless; risk is controlled with quotas, breakers and scope policy | 2026-12-10 | v1 ceiling is two hops |
| D8 | Stack: frontend + backend, backend in **Go**, **Linux first** | 2026-12-10 | The only fixed technical constraint |
| D9 | **No approval on join**: immediate effect plus cluster-wide notification; any member can remove in one click (global). Removed nodes are blocklisted; re-adding needs all-member confirmation | 2026-12-11 | Low friction for routine, high friction for exceptions |
| D10 | **"Same user" = a user cluster**: its nodes are instances of one subject, sharing **resources**, **administrative authority** and **social identity** (friendships propagate cluster-wide; clusters fully interconnect) | 2026-12-11 | Supersedes the "circle" framing in D5 |
| D11 | Cluster authentication is **deferred to v1.1**; v1 mitigates with instant notification, blast-radius disclosure, one-click removal and credential invalidation | 2026-12-11 | Known risk, explicitly accepted |
