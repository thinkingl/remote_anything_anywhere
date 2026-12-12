# Remote Anything Anywhere

> Turn every machine into a node. Share any capability you own — with anyone you trust — without a center.

[中文](./README.zh-CN.md) · **English**

`Status: requirements phase` · `License: TBD` · `Linux first` · `Go backend`

> ⚠️ **No code yet.** This repository contains requirements and design intent only.
> The model below is a draft under review — see [open questions](./docs/requirements.md#13-open-questions).

---

## The idea

Your computing is scattered across a laptop, a NAS, a work box, a VPS, a Raspberry Pi. Each one has something the others need: files, bandwidth, an exit with a public IP, a service that only listens on the LAN. Today you stitch them together with four unrelated tools, and every grant ends up buried in `authorized_keys`, firewall rules or a tunnel token.

**Remote Anything Anywhere makes capability a first-class object.**

- Every running instance is a **node**, identified by a key pair it generates itself.
- A node exposes **resources** — a directory's read access, a port, an SSH service, its public IP, the ability to relay for others.
- Nodes pair directly with an **invite code plus a confirmation code**. No account server, no admin panel.
- A **grant** is directed, per resource, time-boxed and revocable.
- Your own nodes form a **cluster**, like instances of one system: pair once, and the cluster shares **resources, administrative authority and friendships**. Adding a device adds a new limb to the whole cluster.
- Any node with a public IP can **relay** signaling or ciphertext for others — the relay cannot read it. Borrowing is on by default for two hops, with quotas and circuit breakers.

No center. No single point of trust. The network grows because people pair with people.

## How it works

```
┌──────────────┐    L2 same user, full share   ┌──────────────┐
│   node A     │◀═════════════════════════════▶│   node B     │
│   laptop     │                               │    NAS       │
│ fs.read      │                               │ fs.write     │
│ svc.ssh      │                               │ net.data     │
└──────┬───────┘                               └──────┬───────┘
       │                                              │
       │            ┌─────────────────────────────────┘
       │            │      L1 trusted, per-resource grants
       ▼            ▼
┌──────────────────────────────────────┐
│              node C                  │
│            public VPS                │
│  net.ip / net.proxy / net.signal     │
└──────────────────────────────────────┘
```

1. **Install** on a machine → a node appears with its own identity.
2. **Pair** with another node → one side shows an invite code, both sides show the same confirmation code, a human confirms.
3. **Share** → pick resources, pick a peer, optionally set an expiry and a quota.
4. **Use** → the other side sees the resource and connects directly, or through a relay when NAT says no.

## Resources

| Type | What it shares |
| --- | --- |
| `net.ip` | This machine's public egress |
| `net.proxy` | A SOCKS5 / HTTP proxy |
| `net.tunnel` | A port on this machine, exposed to one peer |
| `net.signal` | Helping two nodes exchange addresses |
| `net.data` | Forwarding encrypted traffic between two nodes |
| `fs.list` / `fs.read` / `fs.write` | A directory tree: list, read, write |
| `svc.ssh` | SSH into this machine |
| `svc.rdp` | Remote desktop |
| `social.friends` | This node's trusted peer list — ids and aliases only |

The set is extensible. A resource type is just a declared shape plus permission semantics.

## Trust, in three levels

| Level | How | What they see | What they may use |
| --- | --- | --- | --- |
| **L0** Stranger | — | Nothing | Nothing |
| **L1** Peer | Invite + confirmation code | Resources marked peer-visible | Only what you grant |
| **L2** Same cluster | L1 + tick "join my cluster" | Everything | Everything + **admin rights**, including future resources |

**Same-user is not "we get along" — it is parts of one subject.** Add a new laptop to a cluster and it immediately holds every other node's resources **and admin rights** — including the NAS it has never talked to; friends you add on it are known to the whole cluster.

That is the point, and it is also the most dangerous thing here: **one compromised member means the cluster is taken over**. So joining needs **nobody's approval** — it takes effect at once and everyone is notified. If any single member dislikes it, **one click removes it for the whole cluster**, credentials die instantly. The removed node is blocklisted and needs unanimous consent to return: low friction for the routine, high friction for the exception.

> There is **no cluster authentication in v1**. Treat it as fit for devices you fully trust; v1.1 adds a second factor for sensitive actions.

Revocation is one click and takes effect in seconds. Same-user is not a separate system — it just collapses per-resource grants into "all of it".

## Principles

1. **No center.** Pairing and transport must work with zero infrastructure. A relay is a peer's favor, not a service you sign up for.
2. **Identity is yours.** Keys are generated locally and never leave the machine in plaintext.
3. **The smallest unit is the resource.** Never "give me the machine" — always "this directory, for an hour".
4. **Relays are blind.** End-to-end encryption means the node carrying your bytes cannot read them.
5. **Direct beats relayed.** Hole-punch when possible; fall back only when you must.
6. **Linux first.** The first platform is the one we run on; cross-platform after v1.

## What it is not

- ❌ Not a hosted service, and not a central account system.
- ❌ Not a general-purpose VPN or global proxy.
- ❌ Not a public file-sharing network or a stranger-to-stranger mesh.
- ❌ Not a fleet-management product — there is no admin over someone else's machine.
- ❌ Not multi-tenant — one node, one owner.

## Status

| Milestone | Theme | Content | State |
| --- | --- | --- | --- |
| Requirements | — | Node/resource/trust model, functional and non-functional requirements | 🚧 in review |
| v0.1 | Connects | Identity + pairing + manual addresses + direct tunnels | ⬜ planned |
| v0.2 | Shares | Files + grants and expiry + local console + clusters | ⬜ planned |
| v0.3 | Reaches | Port tunneling + SSH + hole punching + relay | ⬜ planned |
| v0.4 | Borrows | Two hops + proxy / public egress + quotas and breakers | ⬜ planned |
| v1.0 | Ships | Backup/restore, logging, stability, arm64 | ⬜ planned |
| **v1.1** | Trusts | Cluster second factor for add-friend, remove-member and grant changes | ⬜ planned |

## Quick start

```bash
make build                        # or: go build ./cmd/raa

# one node per machine
./bin/raa --data-dir ./A init
./bin/raa --data-dir ./B init

# A prints an invite, B consumes it
./bin/raa --data-dir ./A invite --listen 127.0.0.1:7421
./bin/raa --data-dir ./B pair --code <invite>

# A grants B access to the "files" resource
./bin/raa --data-dir ./A grant --peer <B node id> --resource files

# A serves a directory
./bin/raa --data-dir ./A serve --listen 127.0.0.1:7420 \
    --console 127.0.0.1:7421 --share ~/shared

# B calls it
./bin/raa --data-dir ./B call --addr 127.0.0.1:7420 \
    --resource files --op list --args '{"path":"."}'
```

Open `http://127.0.0.1:7421` for the local console.

## Documentation

- [Requirements (English)](./docs/requirements.md)
- [Build from source (Chinese)](./docs/build.md)
- [需求文档（中文，主文档）](./docs/requirements.zh-CN.md)
- [Architecture design (Chinese; translation pending)](./docs/design.zh-CN.md)
- [Remote control over the tunnel (Chinese)](./docs/ssh-channel.md)

## Contributing

The project is at the requirements stage, so the most useful contribution right now is **disagreement**: a scenario the model cannot express, a security hole in the trust flow, a requirement too heavy for v1.

- Open an issue with a concrete workflow: "I want to do X from Y".
- Point out a requirement that is wrong, underspecified, or a non-goal in disguise.
- Coding guidelines land once the stack is fixed.

## License

Not chosen yet — candidates are MIT, Apache-2.0 and AGPL-3.0. See [Q13](./docs/requirements.md#13-open-questions).
Until a LICENSE file exists, all rights are reserved.
