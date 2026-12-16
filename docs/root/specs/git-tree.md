---
date: "2026-12-14T17:34:00Z"
dateCreated: "2026-12-14T17:34:00Z"
description: "Part III of the OctoCompose control-plane spec: multi-tier topology, settings delegation and discovery, event-driven Git scaling, the age key hierarchy, and disaster handling."
editor: markdown
published: true
tags: []
title: The Git Tree
leafwiki_id: octoSpec3
leafwiki_title: The Git Tree
leafwiki_created_at: "2026-12-14T17:34:00Z"
leafwiki_updated_at: "2026-12-14T17:34:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# The Git Tree

> **Spec in development.** Part III of the [control-plane spec](/specs), after
> [The Ecosystem](/specs/ecosystem) and
> [SSH Authentication](/specs/ssh-authentication).

This part extends [Part I](/specs/ecosystem)'s "whole configuration lives in
`.git`" and [Part II](/specs/ssh-authentication)'s octogit trust model into a
multi-tier hierarchy of independent repositories. Settled reconciliations with
the earlier parts: bus locks are coordination, never verification ([&sect;4](/specs/ecosystem)
rule 2 amended in &sect;18); the dual-key model below is about _age recipients
only_, never SSH identities ([Part II](/specs/ssh-authentication) stays
one-key-everywhere); tenant isolation is Incus-native, not panel code
([&sect;6](/specs/ecosystem), &sect;20).

## 15. Objective and Principles

**Trust anchors at clusters; machines are disposable.** A cell's identity, keys
and repo are what the tree verifies, so a compromised or lost machine costs a
re-enrollment, never a trust event. octohost executes declared intent
continuously and changes it only by commit: replica counts within declared
bounds, restarts and rescheduling on the substrate, health-gated rollouts inside
a cell are the promise being kept; cross-cell moves, pin upgrades, migrations
and new capacity are changes to the promise and happen only when someone commits
or triggers them. The single exception is stated because it is the substrate's
and not ours: convergence _inside_ a cell is autonomous, convergence _across_
cells never is.

**Authority flows down, information flows up.** Pins, revocations and notices
travel from a tier to its children; metrics and state travel from children to
the tier that owns them, so a zone knows the state of each of its cells, a
region knows its zones, and the root knows the fleet's shape without querying
every leaf. The same bus and the same topology carry both directions: nothing is
aggregated beside the tree, and nothing is visible sideways. Upward reports are
evidence for a human, never a precondition for a decision - a child can report
whatever it likes, so nothing authorizes on an upward claim and health gating
reads local state in the cell that acts.

**The config store is read-mostly.** Many readers, few writers, and every write
deliberate. Verification is per fetched revision and memoizable by
`(repo, sha)` - a commit sha is immutable content, so a verified revision never
needs verifying twice - while reads fan out through overlays and mirrors. The
test for what belongs where: **if it writes on a timer or per request, it is not
config.** Heartbeats, health, status, lease renewals, artifact churn and
autoscaled replica counts belong to the bus, the substrate or the artifact store.

**The git tree is the database for settings, never for deployments.** The tree
stores configuration, trust anchors, and pointers - what *should* run, where,
and who may change it. It does not store deployment state, workload data, or
runtime truth: what is actually running lives on the cells (the Incus
substrate) and on the bus, and deployment payloads live in their own `apps/*`
repos outside the tree (&sect;17). A deployment record committed into a cluster
repo is a *promise* (what was deployed, from which repo and pin, by whom), not
its status, health, or timings. "State lives in Git" means "desired state and
audit history live in Git" - never "running state lives in Git."

**The pins, the pointers and the bus links describe one tree.** A tier is the
same trio at every depth - daemon, bus, store - and no graph is allowed to
disagree with the pins: addressing, messaging and trust are three views of the
same delegation hierarchy, not three topologies an operator has to keep
consistent.

octohost is a distributed control plane built on **Git as the sole source of
truth**, **Incus clusters (cells)** as the compute substrate, and **the bus** -
a separate encrypted and authenticated channel ([&sect;3](/specs/ecosystem)) -
as the coordination and event fabric. Communication never rides in Git; Git
carries only verified state.

- **Zero database for state:** Git holds all desired state, topology, placement,
  and audit history; octohost projects an in-memory overlay of verified
  repositories. No external _state_ database. Caveat, stated honestly: from
  Phase 2 on, the bus's built-in coordination store (a Raft consensus store)
  sits in the **ops critical path for coordination** - locks and Git-primary
  leases (&sect;18) - even though it holds only coordination state, never config
  or secrets. "Zero database" means "no database of record," not "no consensus
  anywhere."
- **Self-managing bootstrap:** `octoctl` bootstraps octohost into a
  self-managing, Git-backed stack.
- **Every layer is skippable:** one operator can run one cluster (`G1`) from the
  minimal path `root + region + cluster + node` without standing up the wider
  tree; a multi-region hoster runs the full tree with the same code paths.
- **octohost cardinality is flexible:** a single `octohost` can walk and serve a
  multi-tier tree, or an operator can run one `octohost` per tier/zone (matching
  [&sect;5](/specs/ecosystem)'s "one octohost, many targets" vs. "many
  octohosts, one operator") - the walker and verification rules are identical
  either way; what differs is only where the verified overlay is served.
- **Even a single-node deployment is the full path
  `root + region + cluster + node`, and its name shows all four labels.** The
  smallest octohost still walks root -> region -> `C(x)` -> its own node repo,
  never a shortened shortcut. In DNS-style naming (&sect;16) a standalone
  install is `offline.single.local.g1.<node>`: the `offline.` marker says the
  root key set is offline, then root label `single`, region label `local`,
  cluster label `g1`, node label `<node>` - four labels after the marker,
  matching the four repos the walker visits. When that node later joins a real
  tree it **drops the `single.local` prefix by re-keying**: joining is a key
  rotation (&sect;22), the new parent provisions downward to the new key, and
  the name becomes e.g. `offline.umbrella.europe.at.jochumdev.g1.<node>`. Same
  depth before and after, so extensions (more zones, deeper delegation -
  &sect;16) are pure additions, never a restructure.
- **Zero upward coupling:** lower tiers move independently and never force
  commits in parent repositories.
- **Boring, inspectable primitives:** plain files in folders, standard Git
  history, `age` ciphertext, native Incus primitives. No custom schema runtime,
  no third-party microVM glue.
- **Scope boundary: octogit is Git only, octoage is age only.** octogit verifies
  single repos and tree walks (from any point in the tree backward to the pinned
  root via `delegations/`); it never parses, verifies, or transports age
  material. All age operations on the tree - recipient/identity resolution,
  downward provisioning, re-encryption, recipient rotation - belong to
  **octoage**, which depends on octogit and runs only on octogit-verified trees
  (after octogit is done, [&sect;2](/specs/ecosystem)). Age rides the tree only
  as ciphertext and recipient files.

## 16. Hierarchical Topology

A tree of **independent Git repositories**, linked only by declarative pointers
(URL + pinned `signers-hash`) - never submodules, never pinned child commit
SHAs. Like DNS, the delegation chain can be **endlessly deep**: the four tiers
below are the conventional shape, not a limit. Any tier repo may delegate
further children via `delegations/` (e.g.
`root -> europe -> eca -> g1 -> rack -> node`), because every repo shares the
same fixed layout (&sect;17) and the walker verifies any depth the same way.
Depth is a policy decision recorded in `_acl`, not a code constraint.

**Leaves are delegations too:** every node is a `delegations/<node>/` entry
under its cluster repo (the `... -> rack -> node` tail of the example above), so
the verified overlay built by the walker enumerates every leaf - which is what
lets octo-hostc answer per-leaf scope questions from the overlay during the SSH
handshake ([&sect;10](/specs/ssh-authentication)).

**Naming is DNS-style: a repo's canonical name is its dot-joined path from the
root.** The root is the umbrella, e.g. `umbrella`, and its key set is offline,
marked by the `offline.` prefix: `offline.umbrella`. Children append one label
per hop via `delegations/<label>/`: `offline.umbrella.europe`,
`offline.umbrella.europe.at`, `offline.umbrella.europe.at.jochumdev`,
`...jochumdev.g1`, and so on - `<more-here>` as deep as policy allows.
`delegations/` entries carry only the leaf label; the full name is reconstructed
by walking the pins back to the root, so the name is never stored twice and
cannot disagree with the tree. The name is a readability convention, not a
mechanism: identity is the pin, so a unit may be reached by any name, address or
port its `repo_read` pointer carries. The `offline.` prefix is part of the
root's name and travels with every descendant name, a permanent reminder that
the top key set is offline (&sect;19).

| Tier            | Example          | Responsibility                                                                  |
| --------------- | ---------------- | ------------------------------------------------------------------------------- |
| Root            | `root`           | Global defaults, top-level `_acl`, region pointers, fleet trust roots           |
| Region          | `europe`, `asia` | Regional defaults, zone pointers, cross-zone workload moves                     |
| Zone            | `eca`, `ecb`     | Zone-local settings, read mirrors, bus leaf connections, cluster pointers      |
| Cluster `C(x)`  | `g1`, `g2`       | A 3-node Incus cluster (cell) `N1..N3`; the target unit for compose deployments |
| Deployment repo | `apps/nextcloud` | Compose manifests + `.age` secrets bound to a target `C(x)`                     |

(The table shows the conventional tiers; any of them may recurse further,
DNS-style.)

Compose projects land on the **cell**, not on hardcoded hosts: Incus schedules
and fails over across `N1..N3`, and `ic-healthd` tracks health without evicting.
Every tier above the cell is **declarative**: settings, delegations, pins - it
holds no live knowledge, so the cell is the only tier with runtime truth and the
only place a deployment can be bound. The cells' machines carry nothing of ours;
per-box insight comes from Incus and `ic-healthd`, not from an agent we ship.

## 17. Settings and Discovery: Per-Repo Layout and Folder Delegation

Every tier repository - `root`, `europe`, `eca`, `g1`, ... - has the **same
fixed top-level layout**, so tooling never has to guess where things live:

```text
_acl        # key-path ACL: which tiers may overwrite vs. extend settings/*
signing/    # every key in one hierarchy: signing/<role>/<uuid>/<n>/{key.pub,expiry,comment,scopes}
            #   <role> = signer | maintainer (reserved, write authority, Part II) or any
            #   access-only role; <n> = version, one dir per key version:
            #   rotation = commit the next <n>, revocation = expiry in the past / remove <n>;
            #   `scopes` (per-repo grants) rides in the same entry for accessor roles,
            #   so grant/revoke is one atomic commit per entry - there is no second store
age/
  recipients/ # who may decrypt this tier's downward payloads (verified during the walk, &sect;19)
  identities/ # this tier's own age identity (public halves only; never private keys)
settings/     # the actual settings: one plain file per key (scalar or line list;
              #   a key may opt into JSON/YAML/.age) - dns_servers, etc.
delegations/  # reserved namespace for child tier repos: delegations/<child>/{repo_read,repo_write,signers_hash}
```

Reserved top-level names: `_acl`, `signing/`, `age/`, `settings/`,
`delegations/`. `_acl` forbids creating settings keys that collide with these
names. (`delegations/<child>/signers_hash` keeps its name for continuity; it
pins the child's `signing/` tree hash.)

There is deliberately **no ancestor-pin directory** (no `_chain/`): every repo
is signed, and each parent pins its child's `signers-hash` in
`delegations/<child>/`, so walking down from the pinned `root` already proves
the entire chain, level by level. Storing ancestor pins inside child repos would
violate zero-upward-coupling the moment a parent rotates its keys - a child
would have to commit upward to record the new pin.

**The tree is not one repo, and zones never block settings.** `root` contains
`delegations/europe` and `delegations/asia`; `europe` contains `delegations/eca`
and friends. Because child pointers live only under `delegations/`, a zone or
region named `dns_servers` can never shadow or block a real setting -
`settings/` and `delegations/` are separate namespaces by construction:

```text
# repo: root
settings/dns_servers
delegations/europe/{repo_read,repo_write,signers_hash}
delegations/asia/{repo_read,repo_write,signers_hash}

# repo: europe                     (its own git repo, pointed at by root's delegations/europe/)
settings/...
delegations/eca/{repo_read,repo_write,signers_hash, apps/nextcloud/target}
delegations/ecb/{...}

# repo: eca                        (its own git repo)
settings/...
delegations/g1/{repo_read,repo_write,signers_hash}
```

Each `delegations/<child>/` folder holds the pointer files for one child repo:
`repo_read`, `repo_write`, `signers_hash`, plus placement
(`apps/<name>/target`). **The address carries no authority**: name, IP, port or
local path are interchangeable, verification is against `signers_hash`, and
moving a repository is one commit with an unchanged pin. A parent controls its
child's read availability and may redirect it - never its integrity, which is
the pin's job (&sect;19). Co-locating them makes a placement change one atomic
commit; `_acl` separates who may edit `target` from who may edit repo URLs.

- **Uniform downward walker:** `octohostd` makes a single downward pass over the
  signed Git repos, `root -> europe -> eca -> g1`, following `delegations/` and
  chain-verifying each repo with **octogit** against its parent's pinned
  `signers-hash`. octogit's scope is exactly this: single repos and tree walks
  backward from any point to the pinned root - it does **not** handle age. The
  same pass resolves **`settings/`, `delegations/`, and the `age/recipients/`
  and `age/identities/`** into one overlay; because those age keys come from
  repos octogit just verified on the same path, authenticated `age` key
  discovery comes for free - no out-of-band keyserver. The age operations
  themselves (parsing recipients/identities, decrypting, re-encrypting,
  provisioning downward) are done by **octoage** on the octogit-verified result,
  never by octogit (&sect;15). The walker overlays each repo's `settings/` into
  an active in-memory view and fails closed on any break: a partial or
  unverifiable path means the overlay is not applied. The root pin plus
  per-level verification is what makes an untrusted read mirror safe (&sect;18).
- **Fetch vs. verify, cleanly split:** **`octohostd`** fetches the repos from
  `repo_read` mirrors, chain-verifies them via octogit, and keeps the verified
  overlay (refreshed on the bus push event, &sect;18 - never polling), which
  its entry points read ([&sect;10](/specs/ssh-authentication)); where the
  overlay physically lives is a storage layout, settled in code. From there it
  is dispatched onward to the nodes/cells octohost controls. Where `octoctl`
  runs standalone, `octoctl` verifies locally using the same `octogit` library -
  same rules, same fail-closed walk, no second implementation.
- **Overwrite vs. extend** is governed by `_acl` per key path under `settings/`.
- **Moves:** intra-zone (`eca/g1` to `eca/g2`) committed inside `eca`'s
  `delegations/`; cross-zone (`eca/g1` to `ecb/g1`) delegated to the common
  parent (`europe`), so no zone unilaterally pushes workloads into a sibling.
- **Deployment repos** (`apps/nextcloud`) stay separate repos bound to a target
  cell; they carry compose manifests and `.age` secrets, never settings. **They
  are the customer's**: hosted anywhere, including outside the fleet, and
  verified against the cell's pin exactly like any other untrusted source. What
  the cluster repo commits is only the **index** of one - where it lives, which
  revision is meant, its signer pin, and the public key material and recipient
  sets it is bound to. Customer content never enters the provider's tree, so
  exit is a fact rather than a promise: the payload stays where its owner put
  it.
- **Deployment repos share octogit's integrity rules in full.** A deployment
  repo is an ordinary octogit repository, not a lighter "app repo" trust level:
  the same `signing/<role>/<uuid>/<n>/` layout, the same commit-0-must-introduce-
  a-maintainer rule, the same `octo-git-verify` pre-receive hook at its push
  boundary when octohost hosts it, and its `signers-hash` pinned by the binding
  cell in the index above. The cell verifies the deployment repo against that
  pin exactly like any other untrusted source; the repo verifies itself against
  its own chain exactly like any tier repo.
- **A deployment repo is never born server-side.** The client-side tool
  (`octocli`) does the proper initialization and upload: it writes commit 0
  introducing the customer's own key under `signing/maintainer/` and signs it
  with their agent key - the genesis self-signing allowance
  ([&sect;8](/specs/ssh-authentication)) - then pushes over `git@`, where
  `octo-git-verify` checks the commit-0 rule. octohost only receives
  repositories; it never creates one and never mints a bootstrap maintainer
  key ([&sect;12.14](/specs/ssh-authentication)).

## 18. Git Scaling and Event-Driven Coordination

- **Read/write separation per repo:** `repo_write` is the primary (octohost's
  own git management by default, any Git host that speaks the same hook rules
  otherwise); `repo_read` mirrors default to `repo_write` in v1. Replication is
  Git-native (post-receive mirror push handled by octohost's own git
  management); octohost never re-implements object replication.
- **Untrusted mirrors:** because octogit verifies the chain on every read, a
  compromised mirror can only stall updates, never forge state.
- **Write scaling/HA:** every tier and deployment is its own repo, so writes
  shard across multiple Git primaries; primary HA is active-passive
  (single-writer block storage or hot standby with a bus lease), never
  active-active Git on shared storage.
- **Zero polling, and a state identity rather than a change notice:** on write,
  a bus message on the repo's event address (`<repo-id>.updated`) carries the
  exact new `commit_sha`. The address names the repository and the payload names the commit; together
  they identify one revision, and a sha alone identifies nothing. A receiver
  converges on that commit and no other: it fetches it, verifies it, applies it,
  and if it cannot obtain it, it backs off, falls back to `repo_write`, and
  fails closed on anything unverifiable. It never substitutes a commit it
  happens to find, so "the newest thing on the mirror" is never the answer - if
  the umbrella says ABC, a cluster wants ABC, not ABD. That is what makes
  desired state addressed by identity instead of by recency: the pins say who
  may author a revision, the sha says which revision is meant, and no mirror can
  steer a leaf to a different history by being faster, louder or compromised.
- **Unverified information does not travel down:** a tier forwards a notice to
  its children only after it has fetched and verified that commit locally, so
  every hop announces only what it holds. A receiver still verifies on applying,
  because a parent's claim is grounded, never authoritative. If a tier cannot
  obtain or verify the named commit it does not forward, its children keep their
  last-known-good overlay and stay put, and the tier alerts - silence is a
  stall, never a lie. Propagation latency is therefore additive per hop, which
  is the price of never relaying an unverified claim; memoised verification
  keeps the cost per revision, not per hop.
- **Locks (rule amendment to [&sect;4.2](/specs/ecosystem)):** the bus provides
  distributed locks and coordination leases - these are _coordination_,
  not verification: a lock may gate **applying** a change, never **verifying**
  one; lock acquisition has a strict timeout and fails closed, and the decision
  core still works with the bus absent. Events remain telemetry; locks are the one
  control-plane use of the bus. **Framing caveat:** the bus's coordination store
  is Raft-backed, so from Phase 2 the stack _does_ run a small consensus store -
  but only for coordination state (leases, locks), never for config, secrets, or
  the record of what happened; the database of record stays Git (&sect;15). Docs
  must not claim "no consensus anywhere," only "no database of record." A lease
  is per domain and a lock never spans tiers, so a genuinely cross-tier
  transaction has no primitive: the limit is stated rather than papered over,
  because a tier's writes must never depend on its parent's bus.

## 19. Security Model and age Key Hierarchy

Trust and confidentiality flow strictly **downward** through the tree.

- **Trust delegation:** each tier has its own `signing/` roles; parents pin the
  child's `signers-hash` (the `signing/` tree hash, DNSSEC-style). A compromised
  child cannot forge parent or sibling state. The effective key set of a repo is
  its own `signing/` _plus_ the keys inherited from its ancestors through the
  delegation pins - so a parent's maintainers can always act in a child
  (break-glass, recovery, demotion), while the child's own keys let it operate
  independently day to day. Demotion (&sect;22) removes exactly that inherited
  top-down set. Roles and entry layout are as in [Part II](/specs/ssh-authentication)
  &sect;8 and &sect;17 above.
- **Accessors: SSH pub keys, and nothing more.** There is **no user management
  in the tree** - an accessor is exactly a key, with the same layout and rules
  as signers (&sect;17); the `scopes` file in the same entry carries per-repo
  grants, so key + scopes grant/revoke is one atomic commit. Accessors are
  resolved in the same downward walk and are valid **anywhere on the path from
  root to target**, inherited top-down like the signer sets. At auth time
  octo-hostc checks the presented key against the union of accessor-role keys
  along the verified path, then applies that entry's `scopes`: `signer`/
  `maintainer` are write authority over Git, accessor roles are login authority
  at the front door - neither implies the other.
- **Offline root key set:** the root
  key is offline and is a small **set of SSH keys and age identities held by
  humans** (e.g. yours plus two others) - the whole tree does not know these
  keys. They are never enrolled in any repo, never mounted on any node, and
  never provisioned downward; the tree knows `root` only through the pinned
  trust root (`signers-hash`), established TOFU-once at bootstrap
  ([Part II](/specs/ssh-authentication)). Root acts exclusively by signing from
  offline - root-maintainer commits, delegation adds/demotions, key rotation -
  and the cascading `age` hierarchy below root starts from the root _identity's_
  wrapped key, not from anything stored in the tree. This is what makes
  &sect;22's "root can be offline" true: root being reachable is the exception,
  not the steady state. **Quorum is honest about what it covers:** for _signing_
  (octogit signer-set changes) the root set is an **M-of-N quorum** per the
  signer-set quorum rules. For _decryption_, raw age is 1-of-N by construction,
  so the root age identity is **never handed to individual humans as age
  recipients** - instead it is held by an **M-of-N custodian**: Vault or any
  KMS/HSM with quorum unseal (e.g. 3-of-5 unseal shares), or a Shamir split of
  the identity file. Unwrapping the root identity - and therefore everything
  below it - then requires M-of-N custodian approval, not any single holder.
  Each hop below root stays 1-of-N in age terms, which is fine: those keys
  belong to tiers, not to humans. The custodian itself is part of the offline
  root set - never mounted on a fleet node, never enrolled in any repo, never
  provisioned downward - so "the whole tree does not know these keys" still
  holds; root-level operations are rare by design (&sect;22), so requiring the
  unseal ceremony for them costs nothing day to day.
- **Cascading age keys:** the offline root key set unwraps Root's identity, Root
  unwraps Region keys, and so on down to cells. Provisioning is downward-only
  and exclusively as `.age` ciphertext to the target recipient - plaintext
  secrets never cross repos, mirrors, or transport. Cross-zone moves re-encrypt
  to the new recipient and drop the old one.
- **Epoch keys (implemented by octoage):** every key rotation in the cascade
  creates a new **epoch** - a numbered key generation with its own identity.
  Ciphertext encrypted under epoch N stays decryptable by holders of epoch N's
  key, so rotation never orphans existing secrets: old epochs are kept for
  decryption, new epochs are used for encryption, and an epoch is retired only
  when no live ciphertext references it (re-encryption sweeps during moves,
  demotions, and routine rotation). This is the git-amage epoch model adopted
  into octoage's design - octoage implements it natively rather than shelling
  out to git-amage, so the tree's age operations stay one library.
- **Dual-key octoctl identity (age recipients only - SSH identity stays one key,
  [Part II](/specs/ssh-authentication)):** each octoctl holds a **Parent Key**
  (issued by the parent; unwraps downward-provisioned _infrastructure_ payloads
  only; break-glass anchor; rotated only by the parent) and a **Local Key**
  (owned locally; day-to-day operational encryption, including all `apps/*`
  secrets; rotated independently with zero parent commits). **Invariant: the
  Local Key's private half is never wrapped upward** - only the Parent Key is
  ever provisioned downward - so no ancestor can walk the cascade into a cell's
  app secrets. A leaked Local Key is rotated locally; a leaked Parent Key or
  decommissioned node is revoked and re-provisioned from above.
- **Payload boundary, reconciling
  [&sect;5](/specs/ecosystem)/[&sect;13](/specs/ssh-authentication) with the
  cascading tree:** two payload types, two rules.
  - **Infrastructure/settings payloads** (tier config, wrapped intermediate
    keys) use the cascading `age` key tree and the dual-key octoctl model above:
    parents provision downward to children, children rotate locally.
  - **Deployment/app secrets (`apps/*`)** are encrypted to the **recipient set
    of the tier the deployment is bound to** (the `target` in the index,
    &sect;17), provisioned downward through that tier's delegations. **The
    stated cost of the cascading model: the binding tier and all its
    delegations can decrypt the deployment's secrets** - binding to a zone
    means the zone and every cluster under it can read them, and any ancestor
    can unwrap the cascade to a key in the subtree. **The end user controls the
    reader set by choosing the binding target:** a cell `C(x)` gives the fewest
    readers (the cell's _Local Key_ only, which is never wrapped upward, so not
    even ancestors can read it), a `rack` delegation level in between gives a
    middle granularity, a zone/datacenter gives the whole zone subtree, a
    region the widest. Cell binding is the default for least readers; wider
    targets are a deliberate, recorded choice. A deployment must declare a
    recipient set, not a single recipient: a secret encrypted to one recipient
    is one-shot and breaks on move or rotation. Cross-zone moves re-encrypt to
    the new recipient set and drop the old. "Root without a master key"
    ([&sect;5](/specs/ecosystem)) therefore survives only in its narrow form:
    secrets bound to a cell's Local Key - or to recipients outside the tree's
    cascade - are unreadable by any ancestor; secrets bound wider are readable
    by the whole bound subtree, and that is the accepted cost of the model.
- **Authority is top-down, and a child cannot veto it.** A parent may redirect a
  child's read path, rotate its keys, or demote it entirely; the child's remedy
  is exit - a verified history it can take elsewhere, and keys that are its
  own - not a veto. Redirecting and demoting affect availability and delegation,
  never integrity: the pin decides what verifies, so a hostile parent can starve
  a child but cannot make it accept a history its own chain rejects.
- **Stated PKI caveat (threat model):** "root cannot read secrets bound to a
  cell's Local Key" is not "root cannot intercept _future_ ones." A compromised
  root controls `signing/`
  and `delegations/`, so it can inject a rogue recipient into `age/recipients/`,
  and the next secret rotation or deployment would encrypt to the attacker. This
  is inherent to any DNSSEC-style tree, not a flaw in this one - but it must be
  written in the threat model so nobody mistakes the first property for the
  second. Mitigation is the offline root key set, not a server: SSH signing
  keys held by a small set of humans, and the root age identity held by an
  M-of-N custodian (Vault/KMS/HSM quorum unseal or Shamir split, &sect;19 above)
  - never a single age recipient.

## 20. Workload Execution and Tenant Isolation

octohost reconciles bound deployment repos onto target cells via incus-compose.

**Deployment authoring may happen in a hosted browser UI, but the git write
always happens client-side.** A user can prepare a change - or a newborn
deployment repo - in the browser; the UI produces a draft bundle that reaches
the client tool over the `octoXXX://` protocol link, the human reviews the diff
there and hits commit+push over `git@`. The trust boundary is settled in
[&sect;3](/specs/ecosystem): served on localhost behind an SSH tunnel, reads
only the verified overlay, no age keys, never commits. Newborn deployment
repos are still created client-side per [&sect;12.14](/specs/ssh-authentication).

**The tree reproduces the workload, never the data.** A deployment is targeted
at a region or a zone, or pinned to a cell; its payload (databases, files,
volumes) lives on shared storage outside the tree. That is what makes a cell
replaceable: a lost machine is the substrate's problem because the data was
never on the machine, and a lost cell is recovered by re-binding its workloads
to another cell with the same storage attached. Snapshots, backup, migration and
re-encryption across cells are a later task, named as such rather than implied
by "state lives in Git".

Tenant isolation is **Incus-native** ([&sect;6](/specs/ecosystem)): restricted
Incus projects per tenant, with `incus-compose up --oci-vm` (Incus
direct-kernel-boot OCI-over-VM: `ContentTypeFS` + virtiofs, no raw disk
images/UEFI, no Kata/Firecracker glue) as the hard KVM boundary for untrusted
services, at stack or per-service (`x-incus-compose`) granularity.

## 21. Phased Plan and Open Decisions

| Phase                     | Scope                       | Deliverables                                                                                                                                                            |
| ------------------------- | --------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1: Single-cell core (v1)  | bootstrap, local execution  | octoctl self-managing bootstrap with dual age keys; folder walker with `repo_read`/`repo_write`; `_acl` overwrite/extend; `incus-compose --oci-vm` onto a 3-node `C(x)` |
| 2: Event-driven scaling   | fleet coordination, mirrors | bus locks; `commit_sha` bus triggers; hub-and-spoke read mirrors with backoff/fallback; active-passive primary HA                                          |
| 3: Full tree and key tree | multi-region                | root->region->zone->cluster delegation; parent-delegated cross-zone moves; offline root key set, downward encrypted-only provisioning, automated recipient rotation     |

Open decisions before implementation: (1) the minimal plain-text `_acl` grammar
mapping key globs to tiers/signers and operations (`set`/`overwrite`/`extend`);
(2) invalid-overlay quarantine: a settings commit failing octogit verification
or `_acl` checks is quarantined while octohost keeps the last-known-good overlay
active on `C(x)` and emits a bus alert; (3) **binding a zone-targeted
deployment**: a customer may target `eca` rather than one cell, but zones hold
no live knowledge, so the cell must be chosen with live capacity in view -
either the customer names the cell, and zone targeting only means something at
bind time, or a bind step shows the zone's aggregate and records the customer's
choice as a commit; (4) **tombstones**: what happens to a delegation's external
mirror and its index when the delegation is removed, so a departed tenant does
not linger as a readable copy; (5) **cross-tier version skew**: what
compatibility one release per tier promises across depths, since intra-tier skew
disappears and inter-tier skew does not.

## 22. Disaster and Maintenance

How the tree degrades, and who may do what while it does:

- **Root reboot is a non-event for the fleet.** Every node keeps working from
  its last _verified_ overlay (cached locally, integrity-checked against the
  pinned `signers-hash` chain). Nodes only notice root when they need something
  new from it - a fresh delegation, a changed pin, a new root-signed policy -
  which happens very rarely. Root outage costs freshness, never integrity: reads
  from untrusted mirrors are verified locally by octo-repod/octogit (&sect;17,
  &sect;18), so a stalled root cannot forge state, only delay it.
- **Root is offline except for root-level delegations.** Adding or demoting a
  root delegation (`europe`, `asia`) is a root-maintainer commit and is the only
  routine operation that needs root. Everything below - zone moves, cluster
  changes, key rotation - is done by the tier's own maintainers without root.
- **Delegation demotion is a downward key operation.** Each octohost can rotate
  its own intermediate age key and re-provision downward payloads to the
  remaining recipients, dropping the demoted one (&sect;19). Demoting a
  delegation = a normal maintainer-signed commit in the parent that removes or
  updates `delegations/<child>/` (new `signers_hash` pin or none), plus rotating
  the child's wrapped age key; from the next verification onward, nodes fail
  closed on the demoted subtree. The offline root key set exists only for
  root-key rotation and disaster recovery - never mounted, never routine.
- **Invalid input is quarantined, not applied** (&sect;21 open decision 2): a
  commit failing octogit verification or `_acl` never reaches the overlay; the
  last-known-good overlay stays active and a bus alert fires.
- **Single writer per repo** (active-passive primary with a bus lease,
  &sect;18): no split-brain, so "which state is canonical" is always
  answerable - the primary's history, pinned and TOFU-once bootstrapped. Before
  promoting a standby, the new primary must serve the exact `commit_sha` the
  lease observed, verified by octogit - a mirror that diverged is never
  promoted.
- **Break-glass for a wedged repo is already in the design, just write it
  down:** because key sets inherit top-down (&sect;19), a child whose
  maintainers were all revoked by mistake is fixed from above - a parent
  maintainer signs the recovery commit into the child. A wedged _root_ is fixed
  by the offline root key set (&sect;19), the human quorum. What is never done:
  force-push or `git reset` around the hook, or a self-approval rule in the
  chain walk - octogit's first-parent walk and revocation monotonicity stay
  absolute, and recovery rides the existing trust paths.
- **Node loss is re-enrollment, not restore**
  ([&sect;12.12](/specs/ssh-authentication)): fresh node key on a fresh volume,
  secrets re-encrypted to the new recipient, old identity revoked in one signed
  commit.
- **Joining and moving are the same operation: a key rotation.** Rotating a
  node's key is what moves it between delegations - and joining an existing tree
  is just the special case of rotating _from nothing_ (no key) to the new
  delegation: the new parent provisions downward to the new key (re-encrypting
  the node payload), and any old delegation's pin/revocation cuts the old key
  off. Moving is re-key + re-encrypt + revoke, never carrying secrets across;
  same mechanism as cross-zone moves (&sect;17) and demotion, at node
  granularity.
- **Joining works on a populated node.** You can populate a node first and join
  later - the join itself is the reset: the node drops everything except its own
  node repo and re-encrypts the node payload from the root downward (&sect;19),
  so prior state is _overwritten, never read or trusted_. The new key is the one
  the root provisioned and pinned; any old key the node had is simply not in the
  new tree's `signing/` and is revoked on the old delegation's side. What
  matters is not that the node was empty, but that after the join it holds only
  what the trust root provisioned - leftovers from a previous tree or operator
  are discarded by the join, not merged. (A node that fails verification
  mid-join still fails closed, [&sect;12.12](/specs/ssh-authentication).)
- **Mirror lag is retried, not trusted:** `commit_sha` absent from the local
  mirror -> backoff, then fall back to `repo_write` (&sect;18). A mirror can
  stall updates; it can never substitute them.
