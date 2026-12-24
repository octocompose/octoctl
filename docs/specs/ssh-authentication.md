# SSH Authentication

> **Spec in development.** Part II of the [control-plane spec](index.md), after
> [The Ecosystem](ecosystem.md) and before [The Git Tree](git-tree.md).

## 8. The Model

**Two levels, one mechanism, kept distinct.** Authentication, authorization and
integrity are three different questions, and they exist at two levels that must
not be conflated (see [Terms](terms.md)):

- **Operator level (user-facing, "external" auth):** a human authenticates with
  their ssh-agent key at the front door (SSH signature = authentication).
  Authorization is the `scopes` file in their `signing/` accessor entry
  (what they may do). The operator holding the offline root key set is the
  extreme case: never enrolled in any repo, acting only by signing from
  offline.
- **Service level (machine-to-machine, "internal" auth):** tiers authenticate
  each other through the pinned `signers-hash` chain - the root authenticates
  the next zone, which authenticates its clusters, and so on down the tree.
  Authorization is role membership in `signing/` (`signer` signs ordinary
  history, `maintainer` signs store edits, accessor roles log in). Integrity at both
  levels is the same thing: SSH signatures and the octogit chain walk prove
  data is un-tampered; integrity is never a substitute for authentication.

Access is top-down at both levels: an operator's accessor entry valid on
`europe` is valid on all of europe's descendants (zones, clusters, nodes) -
sibling access is inherited, never separately granted ([&sect;19](git-tree.md)).

One mechanism everywhere, no exceptions:

- **Chart signing:** SSH-signed provenance in charts, pinned signer sets with
  quorum rules for signer-set changes.
- **Commit signing:** SSH-signed commits for chart contributions.
- **API authentication:** agent keys via OpenSSH. The browser is never a
  principal; the deployment-only UI carve-out ([Part I](ecosystem.md)
  &sect;3) authenticates no one and touches no keys.
- **Secrets decryption:** the same keys double as age recipients - natively for
  `ssh-ed25519`/`ssh-rsa` key files, through `age-plugin-ssh` when the key lives
  in an agent (&sect;13).

> **The pitch:** SSH keys are the identity system, scopes are per-repo grants in
> the accessor's `scopes` file inside `signing/`, transport is interchangeable,
> and revocation is one atomic commit.

**Key authorization is always human-gated.** A new key (node, teammate) can do
nothing until an existing authorized user approves it, scoped to specific repos.
Authorization is _plain signed data in the projects repository_: each accessor
entry under `signing/<role>/<uuid>/<n>/` carries its `scopes` file next to
`key.pub`/`expiry`/`comment` - one identity, one store, one atomic commit to
grant or revoke, reusable by TUIs and nodes alike.

**The trust model is the charts model, already implemented in octoctl, being
extracted into `octocompose/octo/git`.** The `signing/` hierarchy (keys, roles,
and each accessor entry's `scopes`) and the CA both chain the same way the
charts implementation chains chart-repo signers (see the separate "Charts and
Trust" note); the chaining policy (`signers-hash` pin, first-parent walk,
handoff and monotonicity rules, add/revoke-key operations) lives in that one
library, not in each tool. The projects repo carries the unified key hierarchy
**`signing/<role>/<uuid>/<n>/{key.pub,expiry,comment}`** (one version dir per
key version; `key.pub` is the OpenSSH public key): rotation = committing the
next `<n>`; revocation = an `expiry` timestamp in the past (RFC 3339 UTC, so
history signed before the expiry stays valid while later commits are rejected)
or removing the version dir - the `signing/`-layout successor of the charts'
`.pub.revoked` cutoff sidecar. (Timestamp trustworthiness is inherited from the
octoctl charts implementation, not re-invented here: a key's validity is
evaluated against the **parent commit's** `signing/` tree, so once revoked in a
parent, no descendant commit signed by that key is valid regardless of its
claimed timestamp - Git author/committer dates are untrusted headers - and the
hook rejects commits whose timestamps are skewed beyond wall-clock bounds.
octogit implements exactly this policy.) Deployments pin the `signing/` tree
hash (`signers-hash`); every pull/verify walks the first-parent chain between
the old and new revision enforcing signer handoffs and revocation monotonicity;
and bootstrap is TOFU-once, done interactively at first use
(`octo trust add`-style confirmation) rather than silently. Human-gated key
authorization and the signer set are therefore the same governance applied at
two layers: who may sign store edits, and what a key may do.

**Two roles, two relations, disjoint sets.** Under `signing/`, the reserved
roles are `signer` and `maintainer`: `signing/signer/<uuid>/<n>/` holds the
keys whose signatures are accepted on ordinary history commits;
`signing/maintainer/<uuid>/<n>/` holds the keys whose signatures are accepted
on store-edit commits - changes to `signing/` (keys, roles, and each entry's
`scopes`), `_acl`, and `delegations/`. (Any other role under `signing/` is
access-only - [Part III](git-tree.md)'s accessors, [&sect;19](git-tree.md).)
The verifier enforces the split by path: a commit touching `signing/`, `_acl`,
or `delegations/` is accepted only when signed by an existing maintainer from
the parent commit; any other commit (`settings/`, `age/`, app content) only
when signed by an existing signer from the parent commit. The sets are
disjoint - one key, one role, the same key material never enrolled under
both - so a maintainer key's signature is never accepted on ordinary history
and a signer key's never on a store edit; a maintainer's day-to-day commits go
out under a separate signer key. Maintainers are therefore the only role that
can change who else is trusted. Commit 0 of a repository (`len(parents) == 0`)
must introduce and be signed by a maintainer - the genesis carve-out, the one
commit where a maintainer signature covers ordinary paths too - and may also
introduce the repository's first signer keys; nodes never commit until a
maintainer exists and has enrolled their signer key, so there is no
mid-history first-maintainer exception. **Repositories are only ever created
client-side** (&sect;12.14): the human's client tool initializes the repo and
uploads it, so the server never creates a repository and never holds a
bootstrap maintainer key - there is no server-side exception at all. Roles are
explicit in the path, not implied by a directory: a key is a maintainer or a
signer or an accessor, never two at once, and there is no fourth kind.

**Validity and authority are both provable from a clone; canonicity is not.**
The chain walk verifies signatures, handoffs, monotonicity and expiries, and it
also verifies the store's own write rule: a commit that edits `signing/`,
`_acl`, or `delegations/` is accepted only when a maintainer signed it, and
any other commit only when a signer signed it. So a clone does prove authority over
the store, and the push boundary is where the one bootstrap allowance lives:
**`octocompose/octo/cmd/octo-git-verify`**, a pre-receive hook (also run in CI)
that enforces exactly those rules - store edits signed by a maintainer,
ordinary commits signed by a signer, commit 0 introducing and being signed by
a maintainer, revocation monotonicity, timestamp skew - and rejects the push
on any violation. The hook and CI are
early rejectors and linters, not trust anchors. What no clone can prove is
that it is the canonical history rather than a well-formed side branch; that is
what the pin and the TOFU-once bootstrap are for. Keep the three questions
apart: validity, authority, canonicity. **Genesis-to-now verification is
anchored, never self-trusting:** because commit 0 always introduces and is
signed by a maintainer (and nodes never commit before a maintainer exists),
octogit can walk a repository from commit 0 to `HEAD` with self-signing allowed
**only** when `len(parents) == 0`. Commits `1..N` never self-approve: every
signature is evaluated against the parent commit's `signing/` tree, and the
path split above decides the role set - a store-edit commit requires a
maintainer from the parent commit, any other commit a signer from the parent
commit. That genesis self-sign is the one
bootstrap allowance, and it is always exercised client-side by the human
creating the repo (&sect;12.14); a genesis walk proves internal chain validity,
not canonicity: the caller still anchors trust against a pinned
`signers-hash` (or interactive TOFU on first use).

**Revocation semantics, stated honestly.** Revoking a key (past `expiry` or
removing the version dir in `signing/`) stops _new_ authentications
immediately - `signing/` is consulted at every challenge, and every reconnect is
a new challenge. **Live sessions are cancelled actively:** every session
registers with octohost at token-mint time (fingerprint -> live session), and on
a revoke octohost cancels each live session of that fingerprint - it signals the
per-session octo-hostc process over the local socket, which closes its channels
and ends the SSH session. Already-minted tokens also die with their short TTL,
so even a session octohost cannot reach (door wedged) is dead within minutes.
The honest residual is only the race between revoke commit and cancel delivery,
bounded by the bus/socket hop - not by connection lifetime. Short TTLs remain
the backstop; any feature that proposes long-lived tokens must carry its own
revocation story rather than inherit this one.

**Node identity is a key generated on the node and kept on a volume.** Each octo
node - the daemon host - generates an SSH key on first boot into its per-node
volume, together with a random hex node name. The pair is the node's identity;
the store holds only the public half under `signing/signer/` - the node's age
recipient and what the audit trail attributes to. A node is a `signer`, never a
maintainer, and never commits before a maintainer exists (commit-0 rule above).
Partial state fails closed, so a name without a key or a key without a name
refuses to boot rather than minting a new identity silently. A lost volume is a
re-enrollment, not a restore (&sect;12.12); dropping a node's decryption rights
is the decommission path.

**Headless machines.** CI, cron, and agents authenticate with a dedicated
narrow-scoped key in the same store, not with protocol exceptions.

## 9. Entry Points and the Front Door

Every front door funnels into the same sshd, underneath which there is one
identity, one auth event, one `signing/` store, one API:

| Entry point               | Who                    | Identity          | Result                                                |
| ------------------------- | ---------------------- | ----------------- | ----------------------------------------------------- |
| `ssh octo@fqdn`           | Terminal and TUI users | ssh-agent key     | session token, minutes long                           |
| `octocli --remote <name>` | Scripts, CI, agents    | ssh-agent key     | session token, minutes long; no long-lived credential |

**SSH is the transport; tokens are what services verify.** Every path starts at
a front door and continues as a token, so no service accepts an identity the
network merely asserts. There is exactly **one kind**: a session token, minutes
long, carrying fingerprint and scopes, minted and signed by the daemon and
accepted only by the daemon.

The door does not mint it, because minting means holding the signing key, and
the door is the most exposed process in the stack. `octo-hostc` reads
`ExposeAuthInfo` and asks the daemon over the local socket for a token for that
fingerprint; the daemon signs and returns it. One extra local call per session,
and the door never holds key material.

```mermaid
flowchart TD
  ssh["ssh octo@fqdn (OpenSSH)"] --> sig
  cli["octocli --remote (CLI)"] --> sig
  sig["SSH signature at the front door"] --> hostc["octo-hostc decision core"]
  hostc -->|"scope lookup"| store["signing/ accessor entries (signed data in Git, each with its scopes file)"]
  hostc --> token["Session token (minutes, daemon-signed)"]
  token --> api["octo API - services authenticate the user by token, service-to-service"]
```

The OpenSSH front door doubles as a router, the same construction that makes
`git@github.com` work:

```
octo@x  ->  octo HTTP API over SSH (subsystem "api" speaking h2c for persistent multiplexed streams, one-shot exec, no shell)
git@x   ->  git store (served by octohost's own git management)
```

One sshd, one port, one key: the username is the route. `ssh -T octo@x` prints
your scopes, like `ssh -T git@github.com` prints your login. The `git` route
delegates to octohost's built-in git management through the same seam: a
per-user `Match User git` block and a helper binary answering from the tree's
`signing/` roles (`signer` for history, accessor roles for git+octo login),
while `Match User octo` answers from the accessor's `scopes` file in `signing/`.

## 10. Architecture: "SSH In, Tokens Out"

The keystone rule: **SSH is the transport, and tokens are what services
verify.** Every facade authenticates at a front door and then continues as a
token; services downstream verify the token and never re-derive identity from
the transport.

**OpenSSH is the front door and the crypto. octo-hostc is the brain. Tokens are
the only thing the doors hand out.**

- We do not implement an SSH server. Stock OpenSSH handles handshake, crypto,
  agent protocol, hardware keys, `sk-` keys: a decade of attacker review we
  inherit for free.
- **The decision core is part of octo-hostc, not a separate server or library.**
  (signature verification, scope evaluation, fail-closed rules) is pure Go:
  stdlib plus `golang.org/x/crypto/ssh`, no framework imports. It answers
  AuthorizedKeysCommand and runs inside the forced command. Token _minting_ is
  not in the door: octo-hostc reports the authenticated fingerprint to the
  daemon and the daemon signs (&sect;9) - a compromised door cannot mint
  anything.
- The OpenSSH integration is standard sshd configuration, nothing custom:

| Directive                                               | Role                                                                                                                                                                                                                                                 |
| ------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `AuthorizedKeysCommand` / `AuthorizedPrincipalsCommand` | sshd asks octo-hostc: "is this key allowed, and as whom?" - invoked **once per key the client's agent offers**, with `%f` (fingerprint) / `%k` (key blob) as arguments, so the lookup is O(1) against the verified overlay (&sect;10 hot path below) |
| `ExposeAuthInfo`                                        | The session process learns which key just authenticated                                                                                                                                                                                              |
| `ForceCommand` + `PermitTTY`                            | One funnel: sshd runs `octo-hostc` and nothing else                                                                                                                                                                                                  |
| `Subsystem api`                                         | Names the api route - see the settled precedence below                                                                                                                                                                                               |

One binary, three routes: `octo-hostc` dispatches on `SSH_ORIGINAL_COMMAND` -
the subsystem sentinel starts the persistent h2c server loop of
[&sect;3](ecosystem.md), an empty command prints your scopes, anything else
is a one-shot exec. Each `octo-hostc` is a single per-SSH-session client: sshd
spawns one process per connection via `ForceCommand`, it serves exactly that
session (its subsystem, its exec, its token request), and it exits when the
session ends; there is no shared, long-lived octo-hostc process on the host.
**Precedence is settled, not to be re-litigated per sshd version:** in OpenSSH,
`ForceCommand` **always overrides `Subsystem`** - sshd runs the `ForceCommand`
binary and sets `SSH_ORIGINAL_COMMAND` to the command string configured after
`Subsystem api` (e.g. `octo-hostc --subsystem api`), not the bare word `api`. So
the shipped fragment is `ForceCommand octo-hostc` +
`Subsystem api octo-hostc --subsystem api`, and octo-hostc matches the _exact_
string `octo-hostc --subsystem api` as its subsystem sentinel.

**AuthorizedKeysCommand hot path, requirement:** sshd invokes the command once
per key the client offers, inside the handshake, so **the door must not walk or
verify a Git tree there**. It takes `%f`/`%k` and answers from `octohostd`'s
already-verified view, fail-closed if that view is absent or stale beyond its
pinned `signers-hash`. Building the view is the daemon's work, not the door's:
`octohostd` fetches the repos from `repo_read` mirrors, chain-verifies them with
octogit, and refreshes on push events (`octo.repo.<id>.updated` carrying the new
`commit_sha`, [&sect;18](git-tree.md)) with zero polling. `octo-repod` is
what makes that easy per connection: it hands the door and the git route the
verified view, so neither keeps state of its own. Where the view physically
lives - daemon memory, the local socket, an on-disk cache - is a storage layout,
settled in code. The _logic_ stays pure and standalone in octo-hostc (stdlib
plus `x/crypto/ssh`); bus absent means stale-but-verified data and fail-closed
on anything unverifiable. (The loopback socket to the daemon remains, but only
for token minting, &sect;9/&sect;12.6 - it is transport, not trust.) And because
the overlay is built from the tree, the tree must enumerate leaves: **every node
is a delegation** (`delegations/<node>/` under its cluster repo,
[&sect;16](git-tree.md)), so the verified overlay knows each leaf and
octo-hostc can answer per-leaf scope questions from it.

This is precisely how git servers work. The shipped artifact is therefore: an
sshd config fragment, the octo-hostc binary, and a container image we control
(documented supported sshd versions, not "any system sshd").

**Tokens.** Token format and `scopes` file schema are formally specified,
versioned documents owned by no component. There is one kind of token, one
signed envelope, one verification path, and exactly one signer: the daemon. The
doors hold no signing key - they prove a fingerprint and ask the daemon to
sign - so a compromised door cannot mint anything, and the most exposed binaries
in the stack carry no secret at rest. Consumers verify the token, not the store:
this keeps the hot path off `signing/` and makes scale-out (several octohost
instances verifying the same tokens under one CA) additive rather than a
redesign. The certificate tier (short-lived SSH _certificates_ whose principals
are scope names) slots into the same construction later without the decision
core changing shape; its CA is the projects repo's `signing/signer/` set,
chained like chart-repo signers (&sect;8).

**Git is served by octohost itself.** octohost's own git management hosts the
repositories behind `git@<fqdn>` and nothing else - no external forge. The API
is over SSH for machines and scripts.

**Known prior art:** git servers routing on usernames (`git@github.com`),
GitHub's SSH-signed commits and "Sign in via SSH", Charm's Wish and Soft Serve
(SSH as application platform), Teleport and Smallstep (certificate brokering).
The primitives are all validated; the specific composition (HTTP-shaped API over
SSH as the only interface, with human-authorized per-repo scopes in Git + age
interop, in a self-hosted tool) is what this project adds.

## 11. What It Gives

- **One identity everywhere, two key pairs where physics demands it.** The same
  key authenticates the terminal, API, and octocli, signs your commits, signs
  charts, and decrypts your secrets. Where a
  post-quantum age recipient is used, that is a second key pair on the same
  device (&sect;13), so "one revoke" means revoking the identity, which covers
  both. Git/login access is answered from the tree's accessor roles under
  `signing/` - the one store separate from scopes, by design (edge case #7).
- **No passwords, no long-lived tokens.** The credential surface is: keys in a
  store, session tokens out (minutes).
- **Hardware-backed authentication for free.** Anything an ssh-agent can hold:
  YubiKeys, `sk-` keys, smart cards. We inherit the support matrix instead of
  owning it.
- **Standard clients, no install.** `ssh octo@x "deployments list"` is a
  complete API call. octocli is a convenience (remotes, formatting), not a
  requirement.
- **No silent TOFU.** Every key is human-authorized against a scope before it
  works; trust never accumulates by accident. The single exception is the
  fresh-install bootstrap ceremony (edge case #9), which is explicit,
  interactive, and closed the moment the first maintainer is pinned.
- **Revocation is one atomic Git change** - key and scopes live in one accessor
  entry, so one maintainer-signed commit revokes login, git access, and scopes
  together; the session-cancel semantics are &sect;8's.
- **Auditability in one vocabulary.** Every decision is a fingerprint plus a
  scope plus a command; the audit log is plain data.
- **Secrets ride the same identity.** The same keys decrypt age-encrypted
  secrets (&sect;13), so "who can deploy" and "who can read the secrets" are the
  same question.
- **Machine identities for free.** A CI runner or agent is just another
  narrow-scoped key in the same store, not a parallel auth system - with the age
  consequence spelled out in &sect;13: no agent, so the native key-file route
  decrypts its secrets.
- **OpenSSH's hardening, inherited.** We own a config fragment and a decision
  library; the handshake, the crypto, and the agent protocol belong to the
  most-attacked SSH implementation on earth.

## 12. Edge Cases

The honest list of what can go wrong and the design's answer:

1. **Revocation latency vs. live sessions.** Covered by &sect;8: new
   authentications stop at once, live sessions are actively cancelled, tokens
   die with their TTL. The honest residual is only the revoke-to-cancel
   delivery race (socket/bus hop, seconds), not connection lifetime; a denylist
   is unnecessary. Any feature proposing a longer-lived token must extend this
   story rather than inherit it.
2. **Headless machines.** No agent, no hardware token. Answer: dedicated
   narrow-scoped machine keys in the same store; the compromise story of a CI
   runner is exactly "revoke that one key," and nothing broader.
3. **The only browser surface is the deployment UI, and it is inert.** The
   browser is never a principal: no browser key, no token, no session. The
   hosted deployment UI can draft changes but cannot commit - octohost ships
   browser-made changes to the client tool, the human reviews and commits
   client-side over `git@` ([Part I](ecosystem.md) &sect;3). The HTTP server
   holds no age keys, so even a fully compromised UI server cannot read
   secrets or author store commits. The residual surface is the UI itself
   (XSS and friends), bounded by exactly those two properties.
4. **Agent forwarding over odd channels.** ssh-agent restricts signatures from
   forwarded agents (`no-restrict-websafe` in ssh-agent(1) exists precisely for
   this class of issue). Before any agent forwarding over nonstandard channels,
   read those semantics; the restriction list is a feature, not a bug to work
   around.
5. **Bus down means external authorizations fail closed.** Authorization
   _questions_ over the bus are control, not telemetry: when the bus is absent,
   local decisions still work (core rule), but any hook-backed or
   external-authorized action fails closed. Operators enabling external
   authorizers put the bus on their ops critical path; the docs must say so.
6. **The octo-hostc <-> octohost local hop.** The door authenticates the
   session, then asks the daemon for a token for the fingerprint it was given by
   sshd, so the daemon decides and the door only reports; the socket's
   permissions are the transport guard, and a hostile local user who reaches the
   socket can replay or intercept tokens, which short TTLs bound - and cannot
   mint one, since no signing key lives on that side. The socket stays
   local-only and owned by the stack's user; document it as transport, not
   identity.
7. **One key, one store, and a third question.** A key is one accessor entry in
   `signing/` (git+octo access and scopes together), so grant and revoke are
   each one atomic commit - there is deliberately no second store to forget. The
   doors are unified and the store is singular. The third question is authority
   over `signing/` itself, answered by the pre-receive hook and CI (&sect;8),
   which puts octohost's git management inside the trust story at exactly one
   point - stated, not hidden.
8. **Port 22 ownership.** Owning port 22 conflicts with a host's existing sshd
   for admin access, and there are two honest answers. The drop-in path: the
   front door runs in the octohost stack with 22 mapped in; the host's admin
   sshd moves to another port (a standard self-hosted pattern), and the install
   docs treat this as a deliberate, visible step, not a surprise. The
   non-invasive path: the front door listens on 2222, admin sshd keeps 22, and
   the docs ship the `~/.ssh/config` snippet and the `ssh -p 2222 octo@x` form.
   Pick per install, and say which is the recommended default.
9. **First key bootstrap.** Human-gated authorization has a chicken-and-egg
    moment on a fresh install: the first key cannot be authorized by a human who
    is not yet authenticated. Answer: the same TOFU-once ceremony the charts
    trust model uses at `octo init` - an explicit, interactive, first-run
    confirmation that pins the operator's key into `signing/maintainer/` and
    `signing/signer/`, with the full first-parent chain verified. Specified by
    the charts chaining model; the only new bit is doing it on the octohost
    console instead of the user's laptop.
10. **Post-quantum is asymmetric across uses.** Secrets default to PQ hybrid;
    SSH identities stay classical-with-hardware until ML-DSA matures. The
    ssh-agent age route is classical by construction. Docs present the decision
    table (&sect;13) rather than implying "my key is post-quantum" as one
    property.
11. **Key rotation is unpinned.** Because one fingerprint spans login, signing,
    and secrets, rotation is a procedure with ordering (add new key, re-encrypt
    secrets to the new recipient, re-authorize, revoke old), not a single
    button. It needs a first-class doc and ideally a `octo key rotate` helper
    eventually. Node keys rotate at deploy time, and decommissioning a node is a
    revocation step in the same commit that removes its record - otherwise the
    store keeps describing machines that no longer exist.
12. **Node identity lives on one volume.** A node's key and hex name survive
    only on its per-node volume (&sect;8): a lost volume is a re-enrollment and
    a re-encryption, never a restore, and two instances mounting one volume are
    one principal. Partial state (name without key, or key without name) fails
    closed rather than minting a silent replacement, and the store needs a view
    of identities that no longer answer so dead hexes get revoked instead of
    accumulating.
13. **Enrollment is the one human gate, and the approval happens off-server on
    the client.** A new key's accessor entry is never uploaded to octohost: the
    client tool fetches the proposal, shows the exact diff (fingerprint, scopes,
    repo), and on OK signs the approving commit with the maintainer's own agent
    key and pushes it to `git@`. The approving commit is produced and signed on
    a human's machine, because the daemon holds no maintainer key and must not -
    that keeps "servers are never maintainers" true and avoids agent forwarding
    (edge case #4). `octocli` does it in one command; plain `ssh` prints the
    command to run elsewhere. If that ever becomes automatable - a self-service
    registration endpoint, a server-side approval, an auto-approved machine key -
    the human gate is gone and the model has become an identity provider, which
    is the boundary [&sect;6](ecosystem.md) draws.
14. **Repository creation is always client-side - the server never creates a
    repo.** The chicken-and-egg of "commit 0 needs a maintainer, but no
    maintainer exists yet" is solved by the human, not the daemon: the
    client-side tool (`octocli`) initializes the repository locally, writes
    commit 0 introducing the human's own key under `signing/maintainer/` plus
    a second key under `signing/signer/` for day-to-day commits (a maintainer
    signature is not accepted on ordinary history), and signs commit 0 with
    the maintainer key - the genesis self-signing allowance
    (`len(parents) == 0`), the one bootstrap case the chain model permits.
    The client then uploads the repo over `git@`; `octo-git-verify` at the push
    boundary checks that commit 0 introduces and is signed by a maintainer and
    rejects anything else. octohost only ever *receives* repositories, so it
    never holds a maintainer key, never mints a bootstrap key, and a host
    compromise can never author store commits - there is no server-side
    exception left to fence in. The same flow covers deployment repos
    ([Part III](git-tree.md)): `octocli` does the proper initialization and
    upload of the `apps/*` repo, bound to its target cell in the index.

## 13. Secrets and Post-Quantum: age, with the Same Keys

Secrets are age-encrypted files in the projects repository (`age`), decryptable
by:

| Route                        | Key type                                           | Post-quantum?                                | Hardware?          |
| ---------------------------- | -------------------------------------------------- | -------------------------------------------- | ------------------ |
| age PQ draft (`age1pq1...`)  | ML-KEM-768 + X25519 hybrid                         | yes (spec draft, not a stable release)       | key file           |
| age-plugin-yubikey (PQ mode) | ML-KEM-768 kept as a PIN-protected PIV data object | yes (stored on device, decapsulated on host) | stored             |
| age native SSH recipients    | `ssh-ed25519` / `ssh-rsa` key file, no plugin      | no                                           | no                 |
| age-plugin-ssh + ssh-agent   | Ed25519/RSA through the agent                      | no                                           | yes                |
| age-plugin-yubikey (classic) | X25519 in PIV slot                                 | no                                           | executed on device |
| age-plugin-fido2-hmac        | any FIDO2 token                                    | no                                           | yes                |

Positions:

- **SSH identities stay classical-with-hardware** (auth and signing care about
  _who_, not forward secrecy). PQ SSH signing (ML-DSA) arrives later as firmware
  and OpenSSH support mature.
- **Secrets default to PQ hybrid** (native `age1pq1...` recipients, or the
  YubiKey PQ mode), because secrets are the files that may still be confidential
  in twenty years. The native route is a C2SP spec draft at the time of writing:
  pin the exact plugin and version in the install docs rather than asserting
  "age does this".
- The interim YubiKey PQ modes store the key on the token but decapsulate on the
  host: protection against harvest-now-decrypt-later and key-file theft, not
  against a fully compromised host. The age PQ warning page is linked from our
  docs.
- The ssh-agent recipient route stays classical by construction
  (signature-based, no KEM operation available through the agent); when PQ
  arrives there it arrives as ML-DSA for _signing_, not as an age recipient.
- **Headless machines have no agent**, so their age route is the native key file
  (`ssh-ed25519` recipient without a plugin) or an age-native PQ recipient; the
  agent route is the hardware-friendly one, not the universal one. Docs must say
  which route a CI runner takes.
- One physical device can host two logical identities (SSH identity + age
  recipient); docs explain the two-identity model from day one.
- **A node decrypts only its own deployment's secrets**, because a cell-bound
  deployment's recipient set is the cell's Local Key, which is never wrapped
  upward (&sect;8, [&sect;19](git-tree.md)). A compromised node therefore
  cannot read a sibling deployment or anything above its cell - key custody,
  not just a policy promise.

## 14. Open Questions

Settled and therefore not listed: the invariants on the [Specs](index.md) page and
the [Terms](terms.md) page. What remains open:

1. **Enrollment ergonomics.** The approval commit must be signed by a maintainer
   on their own machine (&sect;12.13), so the flow for plain `ssh octo@x login`
   is "print the command, run it at your desk" unless a local `octocli` can hand
   the signed approval back. Worth specifying before the flow ships, because a
   clunky gate gets waved through, and a waved-through gate is no gate.
2. **A written threat model.** The client trust surface and "fail-closed
   hooks" need an actual threat-model document (actors, assets, per-surface
   analysis) before they are security statements rather than vibes. This is a
   writing task before the front door is built, not a decision to take.
