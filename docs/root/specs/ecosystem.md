---
date: "2026-12-14T17:34:00Z"
dateCreated: "2026-12-14T17:34:00Z"
description: "Part I of the OctoCompose control-plane spec: the four constitution rules, the parts, the API shape, octohost as one daemon, scaling, and the build order."
editor: markdown
published: true
tags: []
title: The Ecosystem
leafwiki_id: octoSpec1
leafwiki_title: The Ecosystem
leafwiki_created_at: "2026-12-14T17:34:00Z"
leafwiki_updated_at: "2026-12-14T17:34:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# The Ecosystem

> **Spec in development.** Part I of the [control-plane spec](/specs), continued
> in [SSH Authentication](/specs/ssh-authentication) and
> [The Git Tree](/specs/git-tree).

## 1. The Constitution

Every design decision follows four rules. They are a test to apply to every
future change, not just a statement of intent.

1. **Every part is Unix-small and useful on its own.** Each component's README
   must be able to start with "Useful alone: ...". If it cannot be written
   honestly, the part is a module and lives inside something else.
2. **No tool may require a sibling's database or private state format.** The
   only shared contracts are inspectable, manually replicable things: files, Git
   repositories, JSON, exit codes. If a user cannot do by hand what the tool
   chain does automatically, the boundary has leaked.
3. **Every layer is skippable.** The stack works for a user who adopts a single
   tool (that is the adoption funnel), and each additional tool makes the
   previous ones _more_ useful, never _required_. Someone can run incus-compose
   forever and never hear of octoctl.
4. **The one exception: the trust layer.** Composability stops where trust
   starts. Signature verification, certificate authority, and fail-closed rules
   are the kernel: one mandatory, opinionated, boring path. Composability there
   is an attack surface. Trust anchors at clusters, never at machines
   ([&sect;15](/specs/git-tree)).

Scaling follows from the same rules:

- **Vertical** (inside octohost): small programs with clean contracts, shipped
  as _one compose stack with one address_. Internal modularity, external
  simplicity. A self-hosted dashboard must not become eight containers a user
  has to keep alive.
- **Horizontal** (the ecosystem): tools that compose through files, Git, SSH,
  and JSON. Depth is earned by adoption, not declared.

## 2. The Parts

| Component                            | Role                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        | Status             | Works alone?      |
| ------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------ | ----------------- |
| incus-compose                        | Compose-style workloads for Incus, systemd and podman/docker                                                                                                                                                                                                                                                                                                                                                                                                                                                                                | existing           | yes               |
| octocompose/octoctl                  | Local engine wrapper; project lifecycle, health-gated upgrades; API via `octo config validate --json`                                                                                                                                                                                                                                                                                                                                                                                                                                       | existing           | yes               |
| octocompose/charts                   | Git-distributed CUE charts, SSH-signed provenance, `signers/` chaining                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | existing           | yes               |
| lazyincus / lazyoctoctl              | Terminal UIs over the respective layers (`lazyoctoctl` drives octoctl; the name `lazyocto` is reserved for a future TUI over octocli)                                                                                                                                                                                                                                                                                                                                                                                                       | existing / planned | yes               |
| octocompose/octohost                 | Control plane daemon (`octohostd`), the only holder of state: SSH API + token issuer; serves the Git store, fetches the tier repos from `repo_read` mirrors, chain-verifies them with octogit, and keeps the verified overlay its entry points read; publishes pub/sub events to NATS (no hosted UI; the GUI is `octodesktop` on the user's machine)                                                                                                                                                                                        | **designed here**  | as a stack        |
| octo-hostc                           | The `octo@` entry point (`octocompose/octohost/cmd/octo-hostc`): the forced command OpenSSH runs, one process per SSH session, spawned by sshd and gone when the session ends. Holds nothing: it carries the auth decision core, answers `AuthorizedKeysCommand` from the verified overlay, and is a small go-orb client into octohostd                                                                                                                                                                                                     | **designed here**  | part of the stack |
| octo-repod                           | The `git@` entry point (`octocompose/octohost/cmd/octo-repod`), one process per connection: what makes `octo-hostc`'s per-connection life easy - it hands the door and the git route the verified view octohostd holds, so neither walks or verifies a Git tree and neither keeps state of its own                                                                                                                                                                                                                                          | **designed here**  | part of the stack |
| octocompose/octocli                  | User CLI, standalone and dependency-light (`octocli --remote <name>`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | **designed here**  | with a remote     |
| octocompose/octodesktop              | Desktop app (Tauri or Go UI - implementation choice open): the only GUI, for operators on their laptop, using the same ssh-agent key over the same SSH front door; no separate auth, no hosted backend, no browser path                                                                                                                                                                                                                                                                                                                     | **designed here**  | yes               |
| octocompose/octo/octogit             | Git trust-chain library in the shared `octocompose/octo` repo: SSH commit verification against an in-repo signer set, signer add/revoke, genesis/incremental verify, `signers-hash` pinning. Scope: **single repos and tree repos** - walks top-down from the pinned root through `delegations/` pins and verifies every hop. It explicitly does **not** handle age; age verification lives in sibling package `octoage` ([&sect;17](/specs/git-tree)). Extracted from octoctl so octoctl, octohost, and third parties share one implementation. Deps: go-git + x/crypto/ssh only | **designed here**  | yes               |
| octocompose/octo/cmd/octo-git-verify  | Pre-receive / CI binary shipped in `octocompose/octo` (`cmd/octo-git-verify`): enforces the octogit rules at the push boundary - maintainer-signed store edits, commit 0 introducing a maintainer, revocation monotonicity, timestamp skew - reading old and new revisions on stdin, exit non-zero rejects the push. Runs in octohost's own git management as `pre-receive` and in CI as a lint step; same binary, same rules                                                                                                                                      | **designed here**  | yes               |
| octocompose/octo/octoage             | The age layer of the tree (sibling package in `octocompose/octo`): **all age operations on the tree** - recipient/identity resolution from verified `age/recipients/` and `age/identities/`, downward provisioning, re-encryption on moves/demotions, recipient rotation. Depends on `octogit` (runs after it, on octogit-verified trees only); ships after `octogit` is done. `octogit` itself never touches age                                                                                                                                           | **designed here**  | yes               |

One row answers "part of the stack", and that is rule 1 working, not failing:
`octo-hostc` is a module of octohost, shipped inside the stack, not a product a
user adopts separately.

**Flagship products of OctoCompose: `octocli` (the client), `octodesktop` (the
desktop GUI), and `octohost` (the host).**

Deployment model: octohost runs as a compose stack (API, git store, NATS) with
one address, fronted by OpenSSH (see [Part II](/specs/ssh-authentication)).
`ssh octo@x` and `octocli` terminate at the same sshd and the same octo-hostc
dispatch. There is no server-side web UI: the GUI is `octodesktop` on the user's
machine (&sect;2). Git is served by octohost's own git management behind `git@`,
sharing only the sshd front door.

**The whole configuration lives in `.git`.** The trust model (the `signing/` key
hierarchy, whose accessor entries carry their own `scopes`) and the entire
octohost control-plane configuration are plain, versioned files in the projects
repository; only secrets ride alongside, as age-encrypted files
([&sect;13](/specs/ssh-authentication)). octohost keeps no database of its own:
Git is the state, the audit trail, and the backup. A clone of the repo plus the
signer keys is a complete, inspectable description of the system, and every
config change is a signed commit that the chaining model already verifies.

## 3. The API: One Core, Many Facades

The octo control plane's API is **HTTP-shaped** (methods, paths, status codes,
JSON bodies, one OpenAPI document), exposed with three transport bindings, all
guarded by one identity and one `signing/` store:

- **SSH transport (primary):** the client requests the named SSH **subsystem**
  `api` (the way `sftp` is a subsystem) and speaks **h2c (HTTP/2 cleartext)**
  over that persistent channel - the SSH channel itself is the encryption and
  integrity layer, so HTTP/2 runs without TLS inside it, with streams
  multiplexing concurrent requests, so one `ssh octo@x` connection carries a
  whole session. One-shot `exec`
  (`ssh octo@fleet "GET /deployments?target=prod@incus"`) remains as the
  curl-for-humans convenience. No PTY is allocated for API use; PTY is reserved
  for a future remote TUI over `octocli` (`lazyocto`), while `lazyoctoctl` runs
  locally over octoctl.
- **WSS transport for octocli remotes:** `octocli` reaches the same sshd front
  door through a WebSocket on 443 in front of the existing reverse proxy:
  `wss -> byte pipe -> sshd`. The listener terminates TLS (the proxy's
  certificate) and nothing else - no authentication, no decision - so the SSH
  handshake still runs end to end between octocli and sshd, and its security
  property is that an attacker who reaches it is where they would be reaching 22
  directly. TLS is not redundancy here: plain `ws://` on port 80 is mangled or
  blocked by transparent proxies and disagrees with the reverse proxy that
  already owns 443. The two layers protect different hops - TLS from client to
  proxy, SSH from client to sshd - so "one encryption layer" was the wrong rule.
  Transport is chosen per remote rather than encoded in a scheme:
  `octocli --remote prod` reads it from the named-remote config (direct SSH on
  22, or the WSS pipe), which keeps any `http://` from ever meaning "unencrypted
  SSH".
- New capability = one new route in the OpenAPI document; every binding inherits
  it. JSON schemas are versioned from day one.
- Audit logging records key fingerprint plus method and path, written by
  octohost itself: the NATS event stream is the telemetry copy, never the record
  of what happened.
- No server-side web UI, no browser terminal, no browser path: the GUI is
  `octodesktop` on the user's machine (&sect;2), and the browser is never a
  principal. Mobile/tablet triage is deliberately not served by a hosted web UI
  (that would break this invariant); alerts and health are consumable via NATS
  sinks and the SSH API instead.

**octocli** is the _user_ CLI: standalone and dependency-light. It does not
import go-orb; it is always an SSH client, and the transport it uses to reach
sshd comes from the named remote - direct on 22, or through the front door's
byte pipe (`wss -> sshd`, the proxy terminating TLS only) - after which it
speaks h2c over the SSH `api` route (an `h2c` client on top of `x/crypto/ssh`
channels, or plain `exec` for one-shot calls). **octo-hostc** is the _host-side_
command: the forced command the OpenSSH front door runs when someone does
`ssh octo@x`; it is a small go-orb client that connects to the octohost daemon
over local go-orb transports (unix socket, localhost, NATS). No go-orb-over-SSH
transport is needed: OpenSSH carries the bytes to the door, octo-hostc carries
them the last hop.

```
octocli --remote prod deployments list
```

Named remotes in a plain config file mirror git's mental model. The documented
command surface (verb-noun commands, versioned JSON) stays the stable public
API: plain `ssh` with no octocli installed remains a fully supported client, so
non-Go users and scripts never depend on go-orb.

## 4. octohost: the Daemon

octohost is the daemon behind the octo-hostc front door and the octo API. The
property to design for is not "scales far" but "scales without changing the
model".

**Install shape: one release, four processes.** `octohostd` is long-lived and
the only holder of state. `octo-hostc` and `octo-repod` are ephemeral
per-connection entry points that hold nothing: the `octo@` door and the helper
that keeps the door's handshake free of Git work. Stock OpenSSH is the fourth,
never embedded and never ours. `octohostd` may embed the broker and the Git
store, which makes a tier one artefact to package, upgrade and back up - and one
process whose crash takes the store and the bus with it. The trade, stated: an
upstream broker release restarts the API on every tier, a hoster cannot bring
its own NATS, and the degraded paths run only after a crash, which is when they
are least exercised. Intra-tier version skew disappears, and that is the point.

1. **Core primitives stay data, not code.** Identity = SSH key; authorization =
   scopes in signed data; transport = facades. Every future feature (agents,
   teams, second clusters) is new rows in existing tables, not new auth
   concepts. Standing test for every PR: _does this introduce a new kind of
   principal, grant, or token?_ If yes, fight it.
2. **The decision core never blocks on the network.** Signature verification and
   local scope evaluation work with NATS completely absent. NATS carries
   _questions_ ("does key X get scope Y on repo Z?") to external authorizers,
   never _crypto_; every broker-mediated authorization answer has a strict
   timeout and fails closed.
3. **Pub/sub events on NATS are the integration surface.** octohost publishes
   lifecycle and audit events (deploys, upgrades, key authorizations, health
   transitions) to a NATS subject tree; plugins consume them using NATS
   authentication (per-plugin credentials with scoped subscriptions). Events are
   telemetry, not control: fire-and-forget publishing, nothing critical ever
   depends on a subscriber, and a plugin that misbehaves can only lose its own
   view of the world. This is where notification sinks, metrics exporters, and
   team tooling attach without touching core.
4. **Remote hooks are the only decision extension point, and they are boring.**
   octohost calls out with a well-defined question over a boring mechanism (exec
   a program, POST to a URL), stateless, timed out, fail-closed. This is the PAM
   / git-hooks pattern. Signature verification, the CA, and fail-closed rules
   are never hookable: hooks answer "what is this key allowed to do"; nothing
   answers "should this signature count" except the code.
5. **Versioned data, once, formally.** The `scopes` file format (inside
   `signing/` accessor entries) and the token format both carry a version and a
   "can I read this" rule, so the future migrates formats without a flag day.

**Dependency layering:**

```mermaid
flowchart TD
  spec["Spec documents (token, scopes, hooks) - framework-neutral"] --> core["octo-hostc decision core - stdlib + x/crypto/ssh only"]
  core --> octohost["octohost service + octo-hostc - built on go-orb"]
  core --> gorauth["go-orb/auth middleware - any go-orb service (target)"]
  spec --> octocli["octocli / octoctl / lazyoctoctl / node agents - standalone, dependency-light"]
```

- **The decision core lives inside octo-hostc and imports no framework.** Its
  only non-stdlib import is `x/crypto/ssh`, used for material handling, not for
  serving: parsing keys from the `signing/`, fingerprinting, verifying
  signatures from `signing/`, and (later) parsing certificates. No listener, no
  handshake, no agent protocol: OpenSSH performs authentications; octo-hostc
  parses, verifies, and decides.
- **Target (under consideration): the decision core in octo-hostc moves into
  go-orb** as a stdlib-only module (`go-orb/auth`, core importing stdlib +
  `x/crypto/ssh` and nothing else), with go-orb middleware/plugins as the
  integration layer. Any go-orb service then gains "SSH to service token"
  authentication for its RPC layer, and octohost becomes one consumer among
  many. The framework-neutral specs stay OctoCompose-owned documents; governance
  travels with the code: the trust-layer rules (fail-closed, no composability in
  verification, boring release cadence) become the module's contributing rules.
- **go-orb belongs in the service layer**, where its NATS broker plugins, config
  loading, and slog pay rent. OctoCompose is go-orb's flagship consumer and its
  honest critic: framework maintained by the person running its hardest case in
  production. octocli, octoctl, and anything that runs on user nodes stay
  standalone and dependency-light; the go-orb client in the picture is
  octo-hostc, which lives inside the octohost stack where the framework already
  is.

## 5. Scaling

Three distinct things "scale" can mean here, deliberately separated:

**One octohost, many targets (the designed case).** One control plane
dispatching projects to dozens to hundreds of nodes, health-gated, via the agent
tier. Most users who think they need more than one control plane need this.

**Many octohosts, one operator.** Per-domain or per-site control planes reached
through named remotes. Trust is per-instance by design: authorized on cluster A
means nothing on cluster B; revocation does not leak across. Federation happens
through the shared substrate, plain Git mirroring, not a new inter-instance
protocol. The celebrated path stays "small fleet = one octohost"; running five
control planes for one room of servers is ceremony, and the docs say so.

**Many octohosts, many trust domains.** Supported by construction: each domain
verifies what it trusts and refuses what it does not; cross-domain chart sharing
is opt-in per-domain. No cross-cluster trust machinery is built until someone
needs it.

**Multi-team under one trusted operator** is supported: one front door,
team-scoped views, teams as named grant groups in the signed store (membership
is one change, offboarding is one change). Shared chart library (verified by the
operator's signer set) plus private per-team project repos (with private `.age`
secrets) is the natural shape, and the chart/values split doubles as the tenancy
boundary. An operator authorizes keys without being able to read team secrets
(age gives "root without a master key" for free). Explicit boundary:
single-operator multi-team is a feature; **stranger-facing multi-tenancy is not
a goal** (that is hosting-panel territory and needs governance, quotas, and
abuse handling this project deliberately does not ship). The API and scope model
must not _preclude_ it; anyone may build a hosting business as a tenant of the
API.

## 6. Non-Goals and Boundaries

- Not a hosting panel. Capability boundary, not a roadmap item: "octohost is
  single-operator/multi-admin by design; multi-tenancy is not a goal, but the
  API and scope model must not preclude it." Concretely: multi-tenancy is
  expected to arrive as **Incus-native isolation on the cells**: **restricted
  Incus projects** already provide the tenant boundary (per-project resource
  limits and network/storage isolation), with `--oci-vm` (KVM kernel isolation
  per compose service) as the hard boundary for untrusted workloads. octohost
  maps tenants to restricted projects and cells, and provides the primitives a
  hoster needs: per-tenant scopes in the signed store and the audit trail.
  Everything panel-shaped - metering, quotas, signup, abuse handling - stays out
  of the core API and is the hoster's own tooling on top of generic fail-closed
  hooks (&sect;4.4); octohost does not implement the panel itself, and anyone
  may build a hosting business as a tenant of the API.
- No bespoke crypto protocols. The API rides stock SSH; anything new arrives
  through composition of standards or does not arrive.
- No passwords, no long-lived API tokens in the default path.
- No cross-cluster trust machinery before someone needs it.

**License, settled:** every OctoCompose component is Apache-2.0. The permissive
license keeps the API surface open by construction, lets anyone build a hosting
business as a tenant of the API, and puts the commercial surfaces below purely
in the "we choose to offer a managed tier" category, not the "we must protect a
fork" category.

**Commercial surfaces noted, not committed:** hosted/managed control plane
(customers can always leave, because state is Git); team conveniences; fleet
support and operations; trust services (signer management, maybe a CA service).

**Positioning, settled:** the goal is octohost as a platform a hoster drives
**with their own tools** - the API, the `signing/` store, the audit stream, and
the generic fail-closed hooks are the product; the panel is the hoster's, not
ours. Every surface octohost exposes (SSH API, NATS events, hooks) is designed
to be consumed by someone else's code, which is also why state lives in Git: the
hoster can always read it, fork it, and leave.

## 7. Sequencing

Build order for the stack designed in this document (the existing tools are not
sequenced here):

1. **Specs first, before any auth code:** token format (one kind, daemon-signed,
   with TTL and scopes), the `scopes` file schema (inside `signing/` accessor
   entries), the `signing/` key-role layout and its write rule
   ([&sect;8](/specs/ssh-authentication), [&sect;17](/specs/git-tree)), the
   enrollment flow (pending request plus off-server maintainer approval), hook
   protocol: the framework-neutral design artifacts that outlive every
   implementation.
2. **Extract `octocompose/octo/octogit` from octoctl** (verify every commit against
   the in-repo signer set; add/revoke keys as signed commits - new version dir
   or past `expiry`; `signers-hash` pinning of the `signing/` tree), including
   **`octocompose/octo/cmd/octo-git-verify`**, the pre-receive/CI binary that
   enforces the store's write rule, commit-0 maintainer requirement, and
   timestamp skew at the push boundary; the decision core is built into
   octo-hostc in step 3, with the octogit chaining model applied to the projects
   repo.
3. **The front door and daemon:** OpenSSH + sshd fragment + octo-hostc, the
   `octo@x` / `git@x` routes, then octohost behind the door (human-gated
   authorization). The GUI ships as **`octodesktop`** in step 4: a desktop app
   on the user's machine, SSH-only backend, no server-side web UI, no browser
   path.
4. **Later:** octocli (the flagship client, but it has nothing to drive until
   the front door's routes exist, so the front door leads), agent tier,
   certificate tier, go-orb/auth middleware.
