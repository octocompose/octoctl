---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Git-distributed CUE charts monorepo layout, two-level semver/rN immutability, SSH commit verification, source pins, and the local cache.
editor: markdown
published: true
tags: []
title: Charts and Trust
leafwiki_id: octoChrt1
leafwiki_title: Charts and Trust
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Charts and Trust

OctoCompose distributes charts as plain Git repositories verified with native
Git SSH signatures (`gpg.format=ssh`) - no OCI chart registry and no GPG.

## Chart references

Chart references follow Go-style paths with an optional `@<version>` suffix:

- `github.com/octocompose/charts/apps/penpot@v2.19.5/r1` - exact SemVer and
  packaging revision
- `github.com/octocompose/charts/apps/penpot@v2.19.5` - latest `r<N>` revision
  under `v2.19.5/`
- `github.com/octocompose/charts/apps/penpot@v2.19.5-beta.1/r1` - prerelease
- `git.example.com/org/charts.git/apps/penpot@v2.19.5/r1` - self-hosted Git
  server using `.git` to split repo from subpath
- `github.com/immich-app/immich/octo@v3.4.2/r1` - vendor repo hosting its chart
  under `octo/` (see below)
- `github.com/immich-app/immich@v3.4.2` - bare ref: the subpath defaults to
  `octo`, so this resolves to `octo/v3.4.2/r1` in the vendor repo
- `octocompose.dev/v1/apps/immich@v3.4.2/r1` - vanity ref: `octocompose.dev`
  advertises its charts repo via a `?octo-get=1` meta tag, and the `v1` path
  prefix pins branch `v1` of it (see below)

### Vanity refs (`?octo-get=1`)

Known forges (`github.com`, `gitlab.com`, `codeberg.org`, `bitbucket.org`,
`sourcehut.org`) need no setup. Any other dotted host is resolved Go-style:
`GET https://<host>/<path>?octo-get=1` (longest path first, walking up to the
host root) must return
`<meta name="octo-import" content="<prefix> git <repoRoot>">`, where `prefix`
equals the requested path. The canonical identity (pins, signers, cache) is the
repoRoot's host path, so vanity and canonical spellings share trust state.
Resolutions are never written to disk (one in-process memo per command), and
vanity hosts must be HTTPS - the only plain-HTTP exception is loopback
(`localhost`, `127.0.0.1`, `[::1]`), which is what tests use. The mapping is
unauthenticated but harmless beyond redirection: fetched content must still
verify as an SSH-signed commit against the pinned `signers/`.

An optional fourth field pins a branch:

```text
<meta name="octo-import" content="<prefix> git <repoRoot> [<branch>]">
```

Because the lookup walks the longest path first, the branch travels in the
prefix: `octocompose.dev/v1` advertises
`octocompose.dev/v1 git https://github.com/octocompose/charts.git v1`, so
`octocompose.dev/v1/apps/immich@v3.4.2/r1` pins branch `v1`. A meta without the
fourth field keeps meaning the remote's default branch, so a host can still
serve branch-less spellings. `octocompose.dev` serves branch prefixes only, so
its charts are always addressed as `octocompose.dev/<branch>/...`. A branch that
is not a valid git branch name is an error, never a fallback to the default
branch. The `v<N>` spelling follows Go's major-version convention as a
documentation rule, not a protocol one: nothing checks it against chart
versions.

A deployment pins one branch per repo: the source pin holds a single branch, so
adding a chart of a repo already pinned on another branch fails with an error
naming both branches rather than silently moving the pin. Trust is unaffected -
the meta only picks which line gets pinned, and the pinned revision is still
verified against the pinned `signers/`, which lives on every branch.

## Charts monorepo layout

```text
charts/
  cue.mod/
    module.cue                      # module: "github.com/octocompose/charts"
  signers/                          # root trust dir, one .pub file per key
    jochumdev/
      yubikey-1.pub
  packages/<kind>/                  # package kinds (library/, media/, ...); library/ ships
    postgres/
      package.cue                   # package pkg: tag bindings + channels (mutable)
      v15.20.0/r1/version.cue       # package ver: #Service + variants (immutable)
    redis/
      package.cue
      v8.12.1/r1/version.cue
  apps/                             # strictly immutable (<semver>/r<N>)
    penpot/v2.19.5/r1/
      chart.cue                     # meta: { name, appVersion, description, maintainers }
      config.cue                    # values: { ... } schema with *defaults
      services.cue                  # services, secrets, networks, volumes
      services.incus.cue            # optional engine file (@if(incus))
      extensions/                   # optional chart extensions (same CUE package)
        <name>/
      examples/
        default/
          values.yaml             # chart values; validated by octo chart push and CI
          compose.yaml            # full deployment, for extensions/octoctl/multi-chart
```

- **Fixed kind segments, free depth below:** `apps/` and `packages/<kind>/` are
  the only fixed path segments; below them any depth is allowed, and a release
  is the directory ending in `<semver>/r<N>` (e.g.
  `apps/vendor/immich/v3.4.2/r1`). Any directory under `packages/` is a kind, so
  `packages/media/db/jellyfin/package.cue` is a package like
  `packages/library/postgres/package.cue`.
- **Two-level `<semver>/r<N>` versioning:** Parent directories are pure SemVer
  2.0 (`v2.19.5`, `v2.19.5-beta.1`), ordered with standard `semver.Compare`;
  `r<N>` tie-breaks on the integer revision (`r1 < r2 < r10`).
- **Strict immutability:** Already-released directories under `apps/` and
  package version dirs under `packages/<kind>/<name>/<semver>/r<N>/` are never
  modified - always bump to `r<N+1>` (or a new SemVer) using
  `octoctl octo chart version`. Enforced by `octo chart push`,
  `octo chart merge`, and CI. A package's `package.cue` stays editable: moving a
  tag is a one-line diff there.
- **Native CUE imports:** Because the repo root is a standard CUE module, apps
  import `packages/<kind>/<name>:pkg` (e.g. `packages/library/postgres:pkg`) and
  pick a tag (`db.tags."v15"`), and `cue vet` / CUE LSP work out of the box.

## Vendor repo layout (`octo/`)

A vendor (e.g. `github.com/immich-app/immich`) hosts its chart without polluting
its git root: everything octo lives in one directory, which is also the CUE
module root:

```text
immich/
  <vendor's own tree, untouched>
  octo/                             # module root AND the octo namespace (canonical name; .octo/ is accepted too)
    cue.mod/
      module.cue                    # module: "github.com/immich-app/immich/octo"
    signers/                        # trust anchor, sibling of cue.mod
      <name>/<key>.pub
    packages/<kind>/                # optional own packages (same-module imports)
    apps/<app>/vX/rN/               # optional multi-app layout
    v3.4.2/r1/                      # single-app layout
      chart.cue
      config.cue
      services.cue
      examples/
        default/values.yaml
```

The invariant is simple: **`signers/` always lives next to `cue.mod/` (the
module root), not necessarily at the git root.** For the monorepo the module
root is the git root; for vendor repos it is `octo/`. Chart refs then read
`github.com/immich-app/immich/octo@v3.4.2/r1` (chart path `octo/v3.4.2/r1`), and
a bare `github.com/immich-app/immich@v3.4.2` resolves into the `octo/`
namespace. The module path must equal the ref's host path (`.../immich/octo`);
`octo chart push` enforces this for vendor layouts. The same immutability rules
apply: `<module-root>/vX/rN` is never modified once published.

## Pinning and local cache

Deployments pin Git sources and per-target chart versions one file per value:

```text
octocompose/
  sources/
    github.com/octocompose/charts/
      url                           # https://github.com/octocompose/charts.git
      branch                        # main
      revision                      # full 40-char commit SHA
      signers-hash                  # 40-char Git tree SHA of signers/
  signers/
    github.com/octocompose/charts/
      jochumdev/
        yubikey-1.pub
        yubikey-1.pub.revoked       # optional RFC 3339 UTC cutoff + reason
        2026-12-08-yubikey-2.pub
  targets/
    default@incus/
      versions/
        github.com/octocompose/charts/
          apps/penpot               # v2.19.5/r1
          apps/immich               # v3.4.2/r1 (one version file per chart)
```

A deployment with several `x-octocompose.charts` entries has one version pin per
chart (`<repo>/<subpath>`), while all charts of one repo share a single source
pin and signer set.

Chart repos are cached locally as **blobless sparse clones**
(`--filter=blob:none --no-checkout --sparse`) under your OS user cache directory
(`os.UserCacheDir()`):

- Linux / BSD: `~/.cache/octocompose/repos/<host>/<owner>/<repo>/`
- macOS: `~/Library/Caches/octocompose/repos/<host>/<owner>/<repo>/`
- Windows: `%LocalAppData%\octocompose\repos\<host>\<owner>\<repo>\`

Override the cache location with `--cache-dir` or `OCTOCOMPOSE_CACHE_DIR`.
Keeping full commit headers lets `octoctl` walk `<old-revision>..HEAD` for trust
verification while downloading only the needed chart blobs.

## SSH chain of trust

- Each chart repo is a single trust domain defined by the `signers/` directory
  next to `cue.mod/` (the module root; at the git root for the monorepo, under
  `octo/` for vendor repos) - one OpenSSH `.pub` file per key, never deleted.
- Revoked keys keep their `.pub` file and gain a `<key>.pub.revoked` sidecar
  whose first line is an RFC 3339 UTC cutoff timestamp (`2006-01-02T15:04:05Z`)
  and optional second line is a reason. Historical commits signed at or before
  the cutoff remain valid; commits at/after the revocation commit or after the
  cutoff are rejected.
- Users bootstrap trust once during `octo init` (verifying the full first-parent
  `signers/` chain, then TOFU confirmation) or with
  `octo trust add <repo> github:<username>`.
- On `octo pull` and `octo upgrade`, `octoctl` verifies fast-forward ancestry
  and walks first-parent `<old-revision>..HEAD` commits touching `signers/`,
  enforcing active-signer handoffs, split-strict revocation monotonicity, and
  retroactive compromise checks. Local `octocompose/signers/<repo>/` is synced
  automatically whenever the verified `signers/` tree hash (`signers-hash`)
  changes.
- Commits are verified natively in Go via `golang.org/x/crypto/ssh` (including
  FIDO2 `sk-ssh-ed25519@openssh.com` hardware keys).
- `octoctl octo verify --repo <host>/<owner>/<repo>` audits a whole repository:
  every commit reachable from every ref (branches and tags) must carry a valid
  SSH signature from a signer active at that commit, and every chart version at
  the default-branch tip is CUE-validated. Any gap in history is an error, not a
  warning.

## Authoring and publishing

For scaffolding, `@init(...)` prompt defaults, version bumps, `octo chart push`,
and managing `signers/`, see [Chart Maintainers](/chart-maintainers).
