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
| octocompose/octohost                 | Control plane daemon (`octohostd`), the only holder of state: SSH API + token issuer; serves the Git store, fetches the tier repos from `repo_read` mirrors, chain-verifies them with octogit, and keeps the verified overlay its entry points read; publishes events to the bus; serves a hosted UI for deployment authoring only (no keys, no commit power, &sect;3)                                                                                                                                                                                                                              | **designed here**  | as a stack        |
| octo-hostc                           | The `octo@` entry point (`octocompose/octohost/cmd/octo-hostc`): the forced command OpenSSH runs, one process per SSH session, spawned by sshd and gone when the session ends. Holds nothing: it carries the auth decision core, answers `AuthorizedKeysCommand` from the verified overlay, and talks to octohostd over a local transport                                                                                                                                                                                          | **designed here**  | part of the stack |
| octo-repod                           | The `git@` entry point (`octocompose/octohost/cmd/octo-repod`), one process per connection: what makes `octo-hostc`'s per-connection life easy - it hands the door and the git route the verified view octohostd holds, so neither walks or verifies a Git tree and neither keeps state of its own                                                                                                                                                                                                                                          | **designed here**  | part of the stack |
| octocompose/octocli                  | User CLI, standalone and dependency-light (`octocli --remote <name>`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | **designed here**  | with a remote     |
| octocompose/octo/octogit             | Git trust-chain library in the shared `octocompose/octo` repo: SSH commit verification against an in-repo signer set, signer add/revoke, genesis/incremental verify, `signers-hash` pinning. Scope: **single repos and tree repos** - walks top-down from the pinned root through `delegations/` pins and verifies every hop. It explicitly does **not** handle age; age verification lives in sibling package `octoage` ([&sect;17](/specs/git-tree)). Extracted from octoctl so octoctl, octohost, and third parties share one implementation. Deps: go-git + x/crypto/ssh only | **designed here**  | yes               |
| octocompose/octo/cmd/octo-git-verify  | Pre-receive / CI binary shipped in `octocompose/octo` (`cmd/octo-git-verify`): enforces the octogit rules at the push boundary - maintainer-signed store edits, commit 0 introducing a maintainer, revocation monotonicity, timestamp skew - reading old and new revisions on stdin, exit non-zero rejects the push. Runs in octohost's own git management as `pre-receive` and in CI as a lint step; same binary, same rules                                                                                                                                      | **designed here**  | yes               |
| octocompose/octo/octoage             | The age layer of the tree (sibling package in `octocompose/octo`): **all age operations on the tree** - recipient/identity resolution from verified `age/recipients/` and `age/identities/`, downward provisioning, re-encryption on moves/demotions, recipient rotation, and **epoch keys** (git-amage-style key generations: rotate creates a new epoch, old epochs keep decrypting old ciphertext). Depends on `octogit` (runs after it, on octogit-verified trees only); ships after `octogit` is done. `octogit` itself never touches age                          | **designed here**  | yes               |

One row answers "part of the stack", and that is rule 1 working, not failing:
`octo-hostc` is a module of octohost, shipped inside the stack, not a product a
user adopts separately.

**Flagship products of OctoCompose: `octocli` (the client) and `octohost` (the
host).**

Deployment model: octohost runs as a compose stack (API, git store, bus) with
one address, fronted by OpenSSH (see [Part II](/specs/ssh-authentication)).
`ssh octo@x` and `octocli` terminate at the same sshd and the same octo-hostc
dispatch. Git is served by octohost's own git management behind `git@`, sharing
only the sshd front door.

**The whole configuration lives in `.git`** - Git is the state, the audit
trail, and the backup; details in [Part III](/specs/git-tree).

## 3. The API: One Core, Many Facades

The octo control plane's API is **HTTP-shaped** (methods, paths, status codes,
JSON bodies, one OpenAPI document), exposed with one transport binding, guarded
by one identity and one `signing/` store:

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
- New capability = one new route in the OpenAPI document; every binding inherits
  it. JSON schemas are versioned from day one.
- Audit logging records key fingerprint plus method and path, written by
  octohost itself: the bus event stream is the telemetry copy, never the record
  of what happened.
- **No browser auth; one narrow browser UI, for deployments only.** The browser
  is never a principal - authentication stays SSH-only, no browser key, no
  browser token. The single carve-out is a hosted UI for _deployment
  authoring_: it can draft changes but never commit. octohost ships
  browser-made changes to the client tool on the user's machine; the human
  reviews the diff there and hits commit+push, so every git write still passes
  a human in the loop, client-side. Newborn deployments work the same way:
  prepared in the browser, actually created client-side
  ([&sect;12.14](/specs/ssh-authentication)). The HTTP server has **no access
  to any age keys** and therefore cannot read any secrets. The browser-to-client
  handoff is the trust-boundary paragraph below. Mobile/tablet triage and
  alerts are not served by this UI; they stay consumable via bus sinks and the
  SSH API instead.

**Two channels, kept apart:** Git carries only verified state - config, trust
anchors, audit history. All real-time communication (events, locks, alerts,
coordination) happens on **the bus**: a separate encrypted and authenticated
channel, never carried inside Git and never written back into it. The concrete
bus implementation is a deployment choice, settled in code; the invariant is the
separation, not the product.

**The deployment UI trust boundary (settled).** The hosted deployment UI is
served on **localhost on the user's machine** and reached only through an
**SSH tunnel** from octohost - the same front door as everything else, so the
SSH session is the authentication and there is no directly exposed web port.
The UI process reads only the **verified overlay** octohostd holds and holds
**no age keys**: it can display state, never secrets. It cannot commit; its
only output is a **draft bundle** - the proposed change as a structured diff
against the pinned revision. The handoff to the client tool uses a registered
custom protocol link (`octoXXX://`, name not yet fixed; browsers invoke it
exactly like `mailto://`): the browser opens `octoXXX://...` carrying the
draft bundle's reference (the same link also delivers bootstrap/update bundles
to the tool), the OS routes it to the client tool, and the tool fetches the
bundle, **re-verifies it itself** against the pinned `signers-hash` and the
verified overlay, shows the human the exact diff, and only on explicit OK
signs and pushes over `git@`. The boundary in one line: **the browser drafts,
the client tool verifies and commits, the server never sees a key.** A
compromised UI server can at worst emit a malicious draft - which the client
tool's own verification rejects - and can never read secrets or author a store
commit.

**octocli** is the _user_ CLI: standalone and dependency-light. It is always an
SSH client, reaching sshd directly on 22 (per named-remote config), and then
speaks h2c over the SSH `api` route (an `h2c` client on top of `x/crypto/ssh`
channels, or plain `exec` for one-shot calls). **octo-hostc** is the
_host-side_ command: the forced command the OpenSSH front door runs when someone
does `ssh octo@x`; it connects to the octohost daemon over local transports
(unix socket, localhost, the bus). No framework-over-SSH transport is needed:
OpenSSH carries the bytes to the door, octo-hostc carries them the last hop.

```
octocli --remote prod deployments list
```

Named remotes in a plain config file mirror git's mental model. The documented
command surface (verb-noun commands, versioned JSON) stays the stable public
API: plain `ssh` with no octocli installed remains a fully supported client.

## 4. octohost: the Daemon

octohost is the daemon behind the octo-hostc front door and the octo API. The
property to design for is not "scales far" but "scales without changing the
model".

**Install shape: one release, four processes.** `octohostd` is long-lived and
the only holder of state. `octo-hostc` and `octo-repod` are ephemeral
per-connection entry points that hold nothing: the `octo@` door and the helper
that keeps the door's handshake free of Git work. Stock OpenSSH is the fourth,
never embedded and never ours. `octohostd` may embed the bus node and the Git
store, which makes a tier one artefact to package, upgrade and back up - and one
process whose crash takes the store and the bus with it. The trade, stated: an
upstream bus release restarts the API on every tier, a hoster cannot bring
its own bus implementation, and the degraded paths run only after a crash, which is when they
are least exercised. Intra-tier version skew disappears, and that is the point.

1. **Core primitives stay data, not code.** Identity = SSH key; authorization =
   scopes in signed data; transport = facades. Every future feature (agents,
   teams, second clusters) is new rows in existing tables, not new auth
   concepts. Standing test for every PR: _does this introduce a new kind of
   principal, grant, or token?_ If yes, fight it.
2. **The decision core never blocks on the network.** Signature verification and
   local scope evaluation work with the bus completely absent. The bus carries
   _questions_ ("does key X get scope Y on repo Z?") to external authorizers,
   never _crypto_; every bus-mediated authorization answer has a strict
   timeout and fails closed.
3. **Pub/sub events on the bus are the integration surface.** octohost publishes
   lifecycle and audit events (deploys, upgrades, key authorizations, health
   transitions) to a bus address tree; plugins consume them using bus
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
  core --> octohost["octohost service + octo-hostc"]
  spec --> octocli["octocli / octoctl / lazyoctoctl / node agents - standalone, dependency-light"]
```

- **The decision core lives inside octo-hostc and imports no framework.** Its
  only non-stdlib import is `x/crypto/ssh`, used for material handling, not for
  serving: parsing keys from the `signing/`, fingerprinting, verifying
  signatures from `signing/`, and (later) parsing certificates. No listener, no
  handshake, no agent protocol: OpenSSH performs authentications; octo-hostc
  parses, verifies, and decides.
- **Target (under consideration): the decision core moves into a shared
  stdlib-only module** (importing stdlib + `x/crypto/ssh` and nothing else), so
  any service gains "SSH to service token" authentication for its RPC layer and
  octohost becomes one consumer among many. The framework-neutral specs stay
  OctoCompose-owned documents; governance travels with the code: the
  trust-layer rules (fail-closed, no composability in verification, boring
  release cadence) become the module's contributing rules.
- **User-facing tools stay standalone and dependency-light.** octocli, octoctl,
  and anything that runs on user nodes import no service framework; only
  octo-hostc talks to the daemon, over local transports, from inside the
  octohost stack.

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
is one change, offboarding is one change). Shared chart library plus private
per-team project repos is the natural shape, and the chart/values split doubles
as the tenancy boundary. An operator authorizes keys; what they can read is set
by the binding target of each deployment (cell binding keeps even root out -
the Local Key is never wrapped upward - while wider targets let the whole bound
subtree read, the accepted cost of the cascading age model,
[&sect;19](/specs/git-tree)). The multi-tenancy boundary is &sect;6 below.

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

**License and positioning, settled:** every component is Apache-2.0, and
octohost is a platform a hoster drives with their own tools - every surface
(SSH API, bus events, hooks) exists to be consumed by someone else's code, which
is also why state lives in Git: the hoster can always read it, fork it, and
leave.

## 7. Sequencing

Build order for the stack designed in this document (the existing tools are not
sequenced here):

1. **Specs first, before any auth code:** token format (one kind, daemon-signed,
   with TTL and scopes), the `scopes` file schema (inside `signing/` accessor
   entries), the `signing/` key-role layout and its write rule
   ([&sect;8](/specs/ssh-authentication), [&sect;17](/specs/git-tree)), the
   enrollment flow (off-server client approval, pushed to git -
   [&sect;12.13](/specs/ssh-authentication)), hook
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
   authorization). No browser auth ships here or later; the deployment-only UI
   carve-out is &sect;3 above.
4. **Later:** octocli (the flagship client, but it has nothing to drive until
   the front door's routes exist, so the front door leads), agent tier,
   certificate tier, shared auth middleware module.
