# Terms

> **Spec in development.** The shared glossary of the [control-plane
> spec](index.md). Every term used in [The Ecosystem](ecosystem.md),
> [SSH Authentication](ssh-authentication.md), and
> [The Git Tree](git-tree.md) is defined here once. When a term has a
> precise meaning in this spec that differs from common usage, the spec
> meaning wins.

## Security Concepts

| Term | Meaning in this spec |
| ---- | -------------------- |
| **Authentication** | Proving *who* a principal is. In this spec: an SSH key signature at the front door (user/operator level) or a pinned `signers-hash` chain hop (service level). |
| **Authorization** | Deciding *what* an authenticated principal may do. In this spec: `scopes` in a `signing/` accessor entry (user level), or role membership in `signing/` (`signer`/`maintainer`, service level). |
| **Integrity** | The property that data has not been tampered with. Provided by SSH signatures and the octogit chain walk; never confused with authentication. |
| **Validity** | Whether a signature or commit checks out against the rules (role set for the paths touched, expiry, monotonicity). Provable from a clone. |
| **Authority** | Who has power over the store itself. Provable from a clone: a commit editing `signing/` must be signed by a maintainer. |
| **Canonicity** | Whether a clone is *the* canonical history, not a well-formed side branch. Not provable from a clone alone; anchored by the pinned `signers-hash` and TOFU-once bootstrap. |
| **Store edit** | A commit touching `signing/`, `_acl`, or `delegations/` - verified against the maintainer set of the parent commit. Every other commit is ordinary history, verified against the signer set. The two role sets are disjoint: one key, one role, never both. |
| **Fail-closed** | Deny by default. Any unverifiable input, absent dependency, or timeout results in refusal, never in silent acceptance. |
| **Deployment UI (browser)** | The one hosted browser surface. Served on localhost behind an SSH tunnel; reads only the verified overlay; holds no age keys. Outputs a draft bundle handed to the client tool via an `octoXXX://` protocol link; the tool re-verifies, the human commits over `git@`. Never a principal, never commits itself. |
| **TOFU** | Trust On First Use. The bootstrap ceremony where the first `signers-hash` is pinned interactively, once, by a human. |

## Actors and Principals

| Term | Meaning in this spec |
| ---- | -------------------- |
| **Operator** | The offline human (or small human set) holding the root SSH signing keys. Never enrolled in any repo, never mounted on any node. Acts only by signing from offline. The root *age* identity is not held by individuals but by an M-of-N custodian (Vault/KMS/HSM or Shamir split). |
| **Maintainer** | A key role under `signing/maintainer/`. Signs store-edit commits only - changes to `signing/`, `_acl`, `delegations/`. Its signatures are never accepted on ordinary history, so a maintainer's day-to-day commits need a separate signer key. The only role that can change who else is trusted. |
| **Signer** | A key role under `signing/signer/`. Signs ordinary history commits (`settings/`, `age/`, deployments, app content) but never store edits. Nodes are signers, never maintainers. |
| **Accessor** | Any non-reserved role under `signing/<role>/` (e.g. `admin`, `deploy`). Login authority at the front door, carrying a `scopes` file. Not a signer, not a maintainer. |
| **Node** | A machine in a cell. Has an SSH key generated on first boot into its per-node volume, plus a random hex name. Identity = the key pair. |
| **Service principal** | A non-human actor: octohost, octo-hostc, a CI runner, an agent. Authenticated the same way as users (a key in the store), never a separate mechanism. |

## Tree Topology

| Term | Meaning in this spec |
| ---- | -------------------- |
| **Root** | The top tier repo (`offline.umbrella`). Its key set is offline, held by operators. Authenticates the next tier down via pinned `signers-hash`. |
| **Tier** | One level in the delegation hierarchy. The same trio (daemon, bus, store) at every depth. |
| **Region** | A tier between root and zone (e.g. `europe`, `asia`). Holds regional defaults and zone pointers. |
| **Zone** | A tier between region and cluster (e.g. `eca`, `ecb`). Holds zone-local settings, read mirrors, cluster pointers. |
| **Cluster / Cell / C(x)** | A 3-node Incus cluster (e.g. `g1` = `N1..N3`). The target unit for compose deployments. The only tier with runtime truth. |
| **Deployment repo** | A separate customer repo (`apps/nextcloud`) carrying compose manifests and `.age` secrets, bound to a target cell. Shares octogit's integrity rules in full (own `signing/`, commit-0 maintainer rule, `octo-git-verify` at its push boundary); never born server-side. Not part of the settings tree. |
| **Delegation** | A `delegations/<child>/` entry in a parent repo pointing to a child repo (`repo_read`, `repo_write`, `signers_hash`). Every node is a delegation leaf. |
| **Leaf** | The bottom of a delegation chain. Every node is a leaf (`delegations/<node>/` under its cluster repo). |

## Storage Layout (per tier repo)

| Term | Meaning in this spec |
| ---- | -------------------- |
| `_acl` | Key-path ACL: which tiers may overwrite vs. extend keys under `settings/`. |
| `signing/` | The key hierarchy: `signing/<role>/<uuid>/<n>/{key.pub,expiry,comment,scopes}`. One version dir per key version. Rotation = next `<n>`; revocation = past `expiry` or removing `<n>`. |
| `signers-hash` | The pinned hash of a repo's `signing/` tree. Parents pin children's `signers-hash` in `delegations/<child>/`. |
| `settings/` | The actual configuration: one plain file per key. The git tree stores *settings*, not deployments. |
| `delegations/` | Reserved namespace for child tier pointers and placement (`apps/<name>/target`). |
| `age/recipients/` | Who may decrypt this tier's downward payloads. |
| `age/identities/` | This tier's own age identity (public halves only; never private keys). |
| **Overlay** | The verified in-memory view octohostd builds by walking and chain-verifying all tier repos. Entry points read this, never the raw Git tree. |

## Transport and Tokens

| Term | Meaning in this spec |
| ---- | -------------------- |
| **Front door** | The single sshd all entry points funnel through. Routes on username: `octo@` for the API, `git@` for the store. |
| **Session token** | The one token kind: minutes-long, daemon-signed, carrying fingerprint and scopes. Minted by octohostd, verified by services. |
| **h2c** | HTTP/2 cleartext. Runs inside the SSH channel (the SSH channel provides encryption and integrity), multiplexing concurrent requests. |
| **Bus** | The separate encrypted and authenticated channel for all real-time communication (events, locks, alerts, coordination). Git carries only verified state; the bus never carries config, secrets, or the record of what happened. The concrete product is a deployment choice; the separation is the invariant. |
| **Decision core** | The pure-Go (stdlib + `x/crypto/ssh` only) signature verification and scope evaluation inside octo-hostc. No framework imports. |

## Libraries and Binaries

| Term | Meaning in this spec |
| ---- | -------------------- |
| **octogit** | The Git trust-chain library at `octocompose/octo/git`. Verifies single repos and tree walks against pinned signer sets. Never touches age. |
| **octoage** | The age layer at `octocompose/octo/age`. All age operations on the tree: recipient/identity resolution, downward provisioning, re-encryption, recipient rotation, epoch keys. Depends on octogit. |
| **octo-git-verify** | The pre-receive/CI binary at `octocompose/octo/cmd/octo-git-verify`. Enforces the push-boundary rules; exit non-zero rejects the push. |
| **octohostd** | The long-lived daemon: the only holder of state, SSH API + token issuer, Git store, bus publisher. |
| **octo-hostc** | The ephemeral per-SSH-session forced command (`octo@`). Carries the decision core, answers `AuthorizedKeysCommand`, requests token minting. Holds nothing. |
| **octo-repod** | The ephemeral per-connection helper (`git@`). Hands the door and the git route the verified overlay octohostd holds. |
| **octocli** | The user CLI (`octocli --remote <name>`). Standalone, dependency-light, always an SSH client. |

## Age and Key Hierarchy

| Term | Meaning in this spec |
| ---- | -------------------- |
| **Epoch key** | A key-generation in the cascading age hierarchy. Each rotation creates a new epoch; ciphertext encrypted under an old epoch stays decryptable by holders of that epoch's key. Implemented by octoage. |
| **Parent Key** | The age key issued by the parent tier. Unwraps downward-provisioned infrastructure payloads only. Break-glass anchor. Rotated only by the parent. |
| **Local Key** | The age key owned locally by a cell/octoctl. Day-to-day operational encryption (including `apps/*` secrets). Its private half is never wrapped upward. |
| **Cascading age keys** | The downward-only provisioning chain: root identity unwraps region keys, region unwraps zone keys, and so on to cells. Plaintext never crosses repos. |
| **Recipient set** | The declared set of age recipients a deployment's secrets are encrypted to - effectively the subtree of the binding target (cell = fewest readers, zone/region = wider). Must be a set, not a single recipient. |
