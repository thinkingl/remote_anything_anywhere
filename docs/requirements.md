# Remote Anything Anywhere — Requirements

| Field | Value |
| --- | --- |
| Status | Draft, pending review |
| Version | v0.4 |
| Last updated | 2026-12-10 |
| Scope | Product requirements only. **Excludes** architecture and technology choices (technical constraints in §10) |
| Source of truth | The Chinese document [requirements.zh-CN.md](./requirements.zh-CN.md). If the two disagree, the Chinese version wins |

## 0. Changelog

| Version | Date | Change |
| --- | --- | --- |
| v0.1 | 2026-12-10 | Initial draft: remote-access platform assuming a central relay, admin/member roles and agents |
| **v0.2** | 2026-12-10 | **Rewritten from scratch.** The centralized v0.1 model is void. Replaced by a **peer-to-peer node–resource sharing model**: nodes self-identify with key pairs, trust is mutual, resources are granted per peer, and any node can relay signaling or data |
| **v0.3** | 2026-12-10 | Introduced the **trust circle (Circle)**: same-user is transitive and forms an equivalence class rather than an edge, plus circle management and member sync requirements. Relay borrowing opens by default to "two hops along the trust chain", with quotas and circuit breakers. Added §15 decision log |
| **v0.4** | 2026-12-11 | Circle joining is now **approval-free and instant**: circle-wide notification plus one-click removal by any member (removal is global). Removed nodes are blocklisted and re-joining needs all-member confirmation. Added join rate limiting; dropped the join-approval requirements |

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

| Level | Name | Established by | Visible resources | Grants |
| --- | --- | --- | --- | --- |
| **L0** | Stranger | — | None (resource existence must not be probeable) | None |
| **L1** | Trusted peer | Invite code + confirmation-code match | Resources marked "visible to peers" | Per resource |
| **L2** | Same user (same circle) | Invite + confirmation pairing, ticking "this is mine", which joins a **trust circle** (§3.3) | Everything | Full share; new resources and new members auto-inherited |

### 3.3 Trust circles (Circle)

**Definition**: a Circle is an **equivalence class** of nodes. Members automatically full-share with each other, and the relationship is **transitive** — if A and B are in a circle and C is added, then A, B and C are all same-user, even though C never paired with B.

**This *is* the implementation of "same user", not an optional feature**: transitivity is exactly what makes "pair once, all three of my machines are connected" possible.

**Rules**

| # | Rule |
| --- | --- |
| R1 | A node may belong to **several circles**; circles **do not** transmit into each other ("my devices" and "the circle with my partner" stay separate) |
| R2 | Joining is a **circle-level operation**: the new node immediately gains the whole circle's resources, and the whole circle gains its resources |
| R3 | **Joining takes effect immediately** — nobody has to approve; once applied it is broadcast and every member is notified |
| R4 | The notification must carry the **blast radius**: who added whom, and what the new member will get; it **cannot be muted** |
| R5 | Removal is circle-level, immediate for the whole circle, and clears the node's L2 relationships with all members |
| R6 | Circle changes must be **broadcast and notified** to all members; offline members catch up on reconnect |
| R7 | The member table is **eventually consistent**; on conflict, **removal wins** (safety over availability) |
| R8 | Members trust each other automatically without re-pairing, but **reachability is still constrained by the network** — relay borrowing may be the only path |
| R9 | A removed node goes on that circle's **blocklist**; **re-adding requires all-member confirmation** — the only high-friction operation left |
| R10 | Join operations are **rate-limited**: N per node per hour (5 by default) to stop scripted additions |

**Why no approval on join but all-member confirmation on re-join?** A mistaken join can be undone with one click, so the cost is bounded. "You kick me, I add you back" never ends. Friction is not worth it for recoverable mistakes; it is worth it for loops that can paralyze the system.

**Risk that must be stated plainly**

> Compromising any node in a circle means compromising the whole circle's resources. That is the price of transitivity, not a defect.
>
> The defense is three things: **R3 instant notification** (abnormal joins are seen immediately), **R4 blast radius** (people know what to look at), and **R5 one-click removal** (whoever notices can stop the bleeding). Miss any one of them and the circle has contagion but no brakes.
>
> The cost must be acknowledged: there is a **window** between a join taking effect and anyone noticing. That window is compressed by making notifications loud, not eliminated by adding approval friction.

### 3.4 Boundary notes

- Same-user is a **special case, not an exception**: L2 merely collapses per-resource grants into "everything" on top of the same Grant mechanism.
- Directed grants over mutual trust: trust is mutual (both sides confirm each other's key), but "who may use what of mine" is still each side's own decision.

## 4. Glossary

| Term | Meaning |
| --- | --- |
| **node** | One running RAA instance |
| **node_id** | Short unique identifier derived from the public key; stable and globally unique |
| **resource** | A single capability a node offers |
| **manifest** | The structured list of resources a node declares |
| **grant** | A directed authorization: a peer may use a resource |
| **peer** | Another node with an established mutual trust link |
| **SAS** | Short confirmation code computed independently by both sides; must match to proceed (anti-MITM) |
| **tunnel** | An encrypted transport path between two nodes |
| **relay** | A node forwarding signaling or data on behalf of others |
| **signaling** | Address exchange and control messages needed to establish a direct connection |
| **hop** | An intermediate node in the path; direct connections have 0 hops |
| **L0/L1/L2** | See §3 trust levels |

## 5. Roles and scale

### 5.1 Roles

There are **no admins or members** in this model — only three viewpoints:

| Viewpoint | Description |
| --- | --- |
| **Node owner** | Holder of physical/admin access. Decides what a node exposes, whom it trusts, and what it grants |
| **Resource provider** | A node granting access to its own resources |
| **Resource consumer** | A node using someone else's resources |

A single node is often both provider and consumer.

### 5.2 Scale assumptions

| Dimension | Assumption |
| --- | --- |
| Trusted peers per node | 5–50 |
| Circles per node | 1–3 |
| Members per circle | 2–10 |
| Active grants per node | 10–200 |
| Concurrent tunnels | 1–20 |
| Nodes in the network | No global upper bound (no global view exists) |

## 6. Scope

### 6.1 Required in v1

| # | Capability |
| --- | --- |
| 1 | Node identity: key pair generation, node_id derivation, encrypted backup and restore |
| 2 | Mutual trust: invite and confirmation codes, revocation |
| 3 | Trust circles: transitive full sharing, circle-level join/leave, member sync and conflict handling |
| 4 | Resource model: registration, manifest, visibility, toggling |
| 5 | Grants: per-resource, per-peer, time-boxed, same-user full share |
| 6 | Connectivity: direct first, hole punching, relay fallback, reconnect |
| 7 | Relaying: signaling and data, toggleable, rate-limited, with quotas and circuit breakers |
| 8 | Built-in resources: file read/write, SSH, port tunneling, proxy, public egress |
| 9 | Local console: node status, peers, circle members, resources, grants, tunnels, logs |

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

### 7.2 Establishing mutual trust (FR-TR)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-TR-01 | The initiator generates an **invite code** containing node_id, reachable address, a one-time nonce and an expiry | P0 | Valid 30 minutes by default, single use |
| FR-TR-02 | The other side enters the code and a connection is attempted; both enter the confirmation phase | P0 | Confirmation codes appear on both sides within 10 s |
| FR-TR-03 | **Mutual confirmation**: both sides display the same short code and a human must verify a match before trusting | P0 | A mismatch forces rejection; either side cancelling aborts |
| FR-TR-04 | Confirmation codes must resist MITM: computed independently, a man in the middle cannot make both visible codes equal | P0 | Replaying or substituting a key makes the two codes differ |
| FR-TR-05 | On success, persist the peer's node_id, public key and last known address | P0 | A peer that changes address is still recognized by identity, not treated as new |
| FR-TR-06 | Trust can be **revoked**; all related grants die immediately | P0 | No new tunnel can be established within 30 s of revocation |
| FR-TR-07 | Pairing lets you tick "this is mine", joining the peer to a **trust circle**, which triggers full sharing | P0 | Takes effect under the circle rules (FR-TR-10 onward) |
| FR-TR-08 | Untrusted nodes may only attempt a handshake; they must not learn anything about resources | P0 | Resource requests are rejected without leaking resource names |
| FR-TR-09 | Local alias and notes for a peer | P1 | Display-only |
| FR-TR-10 | Create circles, add nodes, remove nodes; **a node may belong to several circles, which do not transmit** | P0 | Two circles never merge their member sets |
| FR-TR-11 | Joining **takes effect immediately**, with no approval from anyone; the event is broadcast to every member at once | P0 | Within 10 s every member — including offline ones on reconnect — sees the event |
| FR-TR-12 | The join notification must carry the **blast radius**: who initiated it, what the node gains, and whether any member has never paired with it | P0 | Content matches what took effect; the notification cannot be muted |
| FR-TR-13 | Circle changes (join/remove/attribute changes) are **broadcast and notified** to all members; offline members catch up | P0 | A member offline for an hour returns to an identical member table |
| FR-TR-14 | Removal is **circle-level**, immediate for everyone, and clears the node's L2 relationships with all members | P0 | The removed node cannot use any circle resource within 30 s |
| FR-TR-15 | Members **trust each other automatically**, no re-pairing | P1 | New members appear in peers' lists without pairing with each of them |
| FR-TR-16 | Member view: member list, online state, connection path, and "paired directly or not" | P1 | Visible on one screen |
| FR-TR-17 | On member-table conflict, **removal wins** | P1 | Inconsistent states resolve to removal, with an alert |
| FR-TR-18 | A removed node goes on the circle's blocklist; **re-adding requires all-member confirmation** | P0 | No member can re-add a blocklisted node without every member confirming |
| FR-TR-19 | Join operations are **rate-limited** (5 per node per hour by default) | P1 | Excess requests are refused and alerted |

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
| FR-GR-04 | Same circle (L2) defaults to **full share**; new resources **and new members** are auto-inherited | P0 | Adding a resource or a member requires no action from anyone |
| FR-GR-05 | Circle sharing can be **closed per resource** (exception list, local to this node) | P1 | Excluded resources are invisible even to circle members |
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

### 7.6 Relaying and multi-hop (FR-RLY)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-RLY-01 | Any node can act as a **signaling relay**, toggleable | P0 | Disabled nodes accept no signaling forwards |
| FR-RLY-02 | Any node can act as a **data relay**, toggleable | P0 | Disabling gracefully closes existing relayed tunnels |
| FR-RLY-03 | Relays can **rate-limit and cap volume**, per peer and globally | P1 | Limits refuse new tunnels or throttle; behavior configurable |
| FR-RLY-04 | **Multi-hop**: A reaches C via B without B terminating encryption | P1 | Capturing at B reveals nothing about A↔C |
| FR-RLY-05 | **Loop prevention** in multi-hop | P0 | A constructed loop fails rather than forwarding forever |
| FR-RLY-06 | Relay scope has four tiers: **circle only / trusted peers only / two hops along the trust chain (default) / any node (v2)** | P0 | Out-of-scope requests are refused and logged |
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
| FR-UI-03 | Pages for identity, peers, circle members, resources, grants, tunnels, logs | P0 | Every object is CRUD-able |
| FR-UI-04 | Pairing wizard: generate invite / enter invite / compare confirmation / join a circle | P0 | Two steps, confirmation code prominent |
| FR-UI-05 | Tunnel view: live path (A → B → C), latency, traffic | P1 | Multi-hop paths visualized |
| FR-UI-06 | UI language: Chinese / English | P2 | Switchable, defaults to browser locale |
| FR-UI-07 | Dark theme | P2 | Follows system preference |
| FR-UI-08 | Circle page: members, **recent joins (who added whom)**, one-click removal, blocklist management | P0 | Join records must show aliases, the initiator and whether you paired directly — not bare node_ids |
| FR-UI-09 | Relay status page: current quotas, usage, breaker state | P1 | One-click reset after a trip |

### 7.9 Audit and observability (FR-AUD)

| ID | Requirement | Pri | Acceptance criteria (summary) |
| --- | --- | --- | --- |
| FR-AUD-01 | Record: trust created/revoked, grant changes, resource toggles, tunnel open/close, resource access | P0 | Each entry has time, peer node_id, resource, outcome |
| FR-AUD-02 | Append-only local logs, configurable retention (30 days default) | P0 | No UI path deletes a single entry |
| FR-AUD-03 | Failed access attempts are logged with the rejection reason | P0 | Unauthorized attempts are traceable |
| FR-AUD-04 | Export logs to a file | P1 | Filter by time range |
| FR-AUD-05 | Base metrics: tunnels, throughput, hole-punch success rate, average hops | P1 | Visible in the console |

## 8. Non-functional requirements

### 8.1 Security (SEC)

| ID | Requirement | Pri |
| --- | --- | --- |
| SEC-01 | Minimal permissions on key files; no plaintext export via UI or API | P0 |
| SEC-02 | The confirmation-code mechanism must resist MITM (independent computation, human-comparable result) | P0 |
| SEC-03 | Deny by default: un granted resources are unreachable; untrusted nodes cannot see manifests | P0 |
| SEC-04 | Local console defends against CSRF and isolates other local user processes (localhost alone is not enough) | P0 |
| SEC-05 | File resources normalize and validate paths; symlinks must not escape the root | P0 |
| SEC-06 | Resource access validates the source grant — knowing an address is never sufficient | P0 |
| SEC-07 | Revocation and disabling take effect within 30 s, including established tunnels | P0 |
| SEC-08 | Sensitive actions (revoke trust, retire identity, open public egress) require confirmation | P0 |
| SEC-09 | Minimize metadata visible to relays (no file contents, no terminal output) | P1 |
| SEC-10 | Dependency scanning; high severity fixed within 7 days | P1 |
| SEC-11 | DoS resistance: per-peer limits on concurrent tunnels and request rate | P1 |
| SEC-12 | **Join messages must be signed** and unforgeable; a forged join must be rejected by the whole circle | P0 |
| SEC-13 | Join **notifications cannot be muted or silenced**; they must name the initiator and the blast radius | P0 |
| SEC-17 | The blocklist must survive restarts and backup/restore | P0 |
| SEC-14 | Relay quotas and breakers must have **secure defaults** — an unconfigured node must not become a public exit | P0 |
| SEC-15 | A removed node gets an explicit rejection on reconnect and cannot reuse cached credentials | P0 |
| SEC-16 | Member-table changes resist replay: sequence numbers plus validity windows | P1 |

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
3. Mark the peer as "this is mine", joining your circle on the NAS.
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

1. A friend's node is suspected compromised → I revoke trust → it loses access within 30 s.
2. If it was in a circle, it is **removed from the circle**, and the whole circle drops it — not just me.
3. I replace my laptop → restore from an encrypted backup → node_id is unchanged and peers need no re-pairing.

**Expected**: revocation is one click and verifiable; restore is invisible to peers.

### F. Adding a third machine to a circle

1. A and B are already in the circle `home`; C is A's new laptop.
2. A pairs with C and ticks "this is mine".
3. C joins at once and gains all of A's and B's resources; A and B gain C's. No approval needed.
4. Everyone is notified: "A added C to home; C will gain access to all your resources", with C's alias and the fact that B never paired with C.
5. B decides this is wrong and removes C in one click — the whole circle drops C, and C lands on the blocklist.
6. If A later wants C back, every member must confirm.

**Expected**: C paired once and is same-user with both A and B; joining has zero approval friction, yet any member can stop the bleeding in seconds.

### G. Relay abuse

1. I let my VPS relay two hops, with defaults: 8 concurrent, 10 Mbps per peer, 50 GB/day.
2. One day traffic triples and failures spike.
3. The breaker trips: that path disconnects within 10 s, the console turns red, requests are refused during cooldown.
4. I check the accounting, find it was a friend's backup job, raise the quota and reset.

**Expected**: the default configuration never turns this VPS into a public exit; problems come with evidence, a switch and a way back.

## 10. Constraints and assumptions

| Type | Content |
| --- | --- |
| **Technical constraint (decided)** | Frontend + backend split; backend in **Go**; **first platform is Linux** |
| Constraint | Pairing and communication must work with no central server (a relay is an optional peer capability, not infrastructure) |
| Constraint | Target machines allow a resident background process; file and SSH resources need no root, port tunneling and network resources may need extra privileges |
| Constraint | Not guaranteed on networks that block all outbound traffic |
| Assumption | Users are comfortable with a shell and can obtain one on each machine |
| Assumption | At least one peer is topologically reachable (manual address entry suffices) |
| Assumption | v1 users are "my own devices plus a few friends", not a stranger network |
| **Trade-off accepted** | Circle transitivity is **intentional**: it makes "pair once, all my machines connect" work. The price is that compromising one member exposes the circle. The mitigations are instant notification, blast-radius disclosure, one-click removal and a blocklist — not removing transitivity |
| **Trade-off accepted** | Joining has no approval step, so a **window** exists between a join taking effect and someone noticing. That window is an explicitly accepted risk; it is compressed by conspicuous notifications, never eliminated by approval friction |
| **Trade-off accepted** | The member table is only **eventually consistent**; there is no global authority. Conflicts resolve to removal: share too little for a while rather than share too much for a second |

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
| Circuit-breaker false positives | < 1% (normal use is not punished) |
| Tools running side by side | From 4 down to 1 |

## 12. Suggested milestones

> Order confirmed (§15 D6).

| Version | Theme | Content |
| --- | --- | --- |
| v0.1 | Connects | Identity + mutual trust + manual addresses + direct tunnels + resource skeleton |
| v0.2 | Shares | File resources (list/read/write) + grants and expiry + local console + **circles** |
| v0.3 | Reaches | Port tunneling + SSH + hole punching + relay |
| v0.4 | Borrows | Two-hop forwarding + proxy / public egress + quotas and breakers |
| v1.0 | Ships | Backup/restore, logging, stability, docs, arm64 |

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
| Q14 | Is "all-member confirmation to re-add a blocklisted node" too heavy? Alternative: only the remover must agree, or a 7-day cooldown lifts the block automatically | Recovery cost after a mistaken removal |
| Q15 | Naming: keep "same user / Circle", or switch to "trust circle / share circle"? "Same user" reads like an account concept | Terminology consistency |

## 14. MoSCoW summary

| Category | Items |
| --- | --- |
| **Must (P0)** | Identity and node_id, encrypted backup, invite + confirmation pairing, revocation, **circles (transitive full share + instant join + notification and blast radius + circle-level removal + blocklist)**, resource model and visibility, per-resource grants with expiry, grant overview, direct connect, hole punching and fallback, signaling and data relay, **quotas and circuit breakers**, loop prevention, E2EE, file list/read, SSH, port tunneling, local console, audit, path traversal and source validation |
| **Should (P1)** | File write, finer quotas, usage accounting, more than two hops, relay scope policy, reconnect, multi-address selection, health checks, log export, metrics, alias, identity retirement, member view |
| **Could (P2)** | Remote desktop, friends-list resource, request/approve flow, third-party resource types, multi-instance, themes and i18n, QR / LAN discovery |
| **Won't (v1)** | Central accounts, public discovery, relaying for arbitrary strangers, Windows/macOS, mobile, multi-user hosts, billing/incentives, general VPN, file sync |

## 15. Decision log

> Confirmed decisions are frozen here to stop them from being re-litigated. Changes append a new row; history is never rewritten.

| # | Decision | Date | Notes |
| --- | --- | --- | --- |
| D1 | **A node is a running RAA instance** (reading A); a host may run several, one by default | 2026-12-10 | Rules out "any software is a node" |
| D2 | Identity is a **locally generated key pair**; `node_id` is derived from the public key; no account system | 2026-12-10 | Algorithm TBD (Q12) |
| D3 | Mutual trust is established with **invite + confirmation codes** | 2026-12-10 | Anti-MITM is mandatory |
| D4 | Bootstrap: **manual address entry in v1**; LAN broadcast and QR later | 2026-12-10 | |
| D5 | **Same-user is transitive**: A–B in a circle plus C makes all three same-user. Implemented as a Circle equivalence class | 2026-12-10 | Circle-level, not edge-level |
| D6 | Milestone order: connects → shares → reaches → borrows → ships | 2026-12-10 | See §12 |
| D7 | **Multi-hop borrowing must be open**, otherwise the product is pointless; risk is controlled with quotas, breakers and scope policy | 2026-12-10 | v1 ceiling is two hops |
| D8 | Stack: frontend + backend, backend in **Go**, **Linux first** | 2026-12-10 | The only fixed technical constraint |
| D9 | **No approval on join**: immediate effect plus circle-wide notification; any member can remove in one click (global). Removed nodes are blocklisted; re-adding needs all-member confirmation | 2026-12-11 | Low friction for routine, high friction for exceptions |
