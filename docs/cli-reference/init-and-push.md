# `octo init` and `octo chart`

## `octoctl octo init`

```bash
octoctl octo init <chart-ref> [dir]   # create a deployment from a chart
octoctl octo init                     # add a target to an existing deployment
```

Initializes a deployment in `dir` (default: current working directory) from a
local path (`./`, `../`, or absolute) or a Git chart reference such as
`octocompose.dev/v1/apps/penpot@v2.19.5/r1` (or `@v2.19.5` for the latest `r<N>`
revision, or without `@` for the latest version). A reference without a subpath
(e.g. `github.com/immich-app/immich@v3.4.2`) resolves into the repo's `octo/`
vendor namespace, i.e. `octo/v3.4.2/r1`. Hosts outside the known forges are
resolved via `?octo-get=1` vanity meta discovery (HTTPS only, loopback
excepted); the canonical repo from the meta tag becomes the pin, signer, and
cache identity.

Without `<chart-ref>`, `octo init` instead adds one target
`octocompose/targets/<name>@<operator>/` to the deployment in the current
directory (or `-P`); see "Adding a target" below.

With `<chart-ref>` but an existing deployment in `dir` (a compose file is
already present, no `--force`), `octo init` instead appends one `- chart:` entry
to the deployment's `x-octocompose.charts` list, asks for its extensions and
values like a new deployment (or takes `--ext` and `--values`), and creates the
secrets the deployment does not have yet. Feature values are not asked for. The
chart version is pinned for every existing target that has none. An already
pinned repo is verified from its pinned revision and signers, without a new trust
prompt;
`compose.cue` deployments are refused (edit `compose.cue` and run `octo pull`).
The new deployment is written in the `charts:` list form:

```yaml
x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/penpot@v2.19.5/r1
      values:
        public_uri: https://penpot.example.com
```

| Flag                           | Description                                                                                                                       |
| ------------------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| `--format <yaml\|cue>`         | Config format (`yaml` writes `compose.yaml`, `cue` writes `compose.cue`)                                                          |
| `-t`, `--target <name>[@<op>]` | Target name (default `default`) and optional operator; cannot be combined with `--operator`                                       |
| `-o`, `--operator <op>`        | Compose operator (`incus`, `podman`, `docker`) for the default target name; cannot be combined with `--target`                    |
| `--cache-dir <dir>`            | Override local Git chart cache directory (`$OCTOCOMPOSE_CACHE_DIR`)                                                               |
| `--ext <name,...>`             | Chart extensions to enable for the first chart (comma-separated or repeated; use `none` to disable defaults)                      |
| `--values <file>`              | Values file used instead of prompting for values (YAML, or CUE with `--format cue`); validated before anything is written         |
| `-y`, `--yes`                  | Skip interactive confirmation and operator prompts (selects `default: true` extensions unless `--ext` is set)                     |
| `-f`, `--force`                | Delete the existing destination directory (or, when adding a target, only `octocompose/targets/<name>@<op>/`) before initializing |
| `--dry-run`                    | Preview initialization without deleting or writing files                                                                          |

For Git chart references, `octo init`:

1. Syncs the repository into the local cache (full clone, no checkout) and
   verifies the SSH signature chain on `HEAD` against the repo's `signing/`
   store next to `cue.mod/` (git root for a monorepo, `octo/` for a vendor
   repo).
2. Prompts to trust those signers and pins the verified `signing/` tree hash as
   `signers-hash` - no key copies are written.
3. Pins the repo under `octocompose/sources/<repo>/{url,branch,revision,signers-hash}`
   and the selected chart version under
   `octocompose/targets/<target>/versions/<repo>/<subpath>`.
4. Runs the selected operator's `Init` hook (e.g. Incus remote, Podman
   connection, Docker context) and saves target vars under
   `octocompose/targets/<target>/`.
5. When the chart provides `extensions/`, lists available extensions with
   descriptions/defaults and prompts which to enable (or applies `--ext` /
   `--yes` defaults), writing the enabled list as `extensions:` under the
   chart's `x-octocompose.charts` entry when non-empty.
6. Walks the effective chart's `values` CUE schema, prompting only for required
   fields of the base chart and enabled extensions, and emitting defaults as
   comments. A blank answer keeps the prompted default; answering `""` or `''`
   sets an explicitly empty string. With `--values <file>`, the file replaces
   the prompts (e.g. a chart's `examples/default/values.yaml`) and is validated
   against the chart before anything is written.
7. Runs chart secret generators/prompts (`x-octocompose.generate` / `prompt`)
   for the base chart and enabled extensions, writing encrypted
   `secrets/<name>.age` files.
8. Writes `.gitignore` ignoring `builds/`, `.env`, and plaintext secrets.

The deployment is built next to `dir` and moved in once it is complete, so a
failed `--force` leaves the existing directory as it was.

### Adding a target

```bash
octoctl -o podman octo init                     # default@podman next to default@incus
octoctl -P ./stack -t staging@docker octo init  # a staging target on Docker, run from elsewhere
octoctl octo init -t qa@podman --yes
```

With no `<chart-ref>`, `octo init` adds one target
`octocompose/targets/<name>@<operator>/` to the deployment in the current
directory (or `-P`). It never touches `compose.yaml`/`compose.cue`, `secrets/`,
`octocompose/{sources,signers,recipients}/`, or other targets:

- `--operator` serves the default target name; a named target carries its
  operator as `-t <name>@<op>`. The two flags cannot be combined.
- The new target's pinned chart versions are seeded offline: the highest pin
  among the name's other targets, else the highest pin of any target. Signature
  verification and moving the target forward stay with `octoctl up` and
  `octoctl octo upgrade -t <target>`.
- `--force` deletes and reinitializes only `octocompose/targets/<name>@<op>/`,
  leaving sibling targets untouched.
- Once a second `<name>@*` target exists, plain `octoctl up` for that name is
  ambiguous; select one with `-o <op>`, `-t <name>@<op>`, or
  `OCTOCOMPOSE_OPERATOR`.

---

## `octoctl octo chart` (authoring)

| Command                                           | Purpose                                                                                                                                                                             |
| ------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `octoctl octo chart init --repo <dir>`            | Scaffold a charts monorepo root (`cue.mod/module.cue`, `signing/`, `packages/`, `apps/`)                                                                                            |
| `octoctl octo chart init --vendor <dir>`          | Scaffold a vendor `octo/` module root inside an existing repo (`octo/cue.mod`, `octo/signing/`, `octo/v1.0.0/r1/`)                                                                  |
| `octoctl octo chart init <dir>`                   | Scaffold a new `<semver>/r<N>` chart directory (`chart.cue`, `config.cue`, `services.cue`, `examples/default/values.yaml`)                                                          |
| `octoctl octo chart copy <from-dir> [new-ver]`    | Copy an existing `<semver>/r<N>` dir to a new revision (`r2`) or SemVer (`v2.6.0/r1`), update version strings, and validate with CUE; without `new-ver`, report findings and prompt |
| `octoctl octo chart package <dir> [--json]`       | Print a package's tag bindings, versions (with variants), and channels; `--json` for scripts                                                                                        |

Use `--module <path>` with `octo chart init` to set the CUE module path
(default: `github.com/octocompose/charts`; with `--vendor`, defaults to
`<origin host>/<owner>/<repo>/octo`). Local Git config (`user.name`,
`user.signingkey`) is used to populate maintainer metadata and the initial
signer key under `signing/` (under `octo/signing/` with `--vendor`).

Without `<new-ver>`, `octo chart copy` first reports, for the app directory
containing `<from-dir>`: open pull requests whose head branch publishes that app
(`octo/<app-dir>/...`), local changes under the app directory relative to the
remote base branch, and the highest SemVer tag of the chart's first service
image, queried anonymously from its OCI registry. It then prompts for the SemVer
and revision, defaulting to `<current-semver>/r<N+1>`, or to the upstream tag at
`r1` when that tag is a newer valid SemVer. With piped stdin the defaults are
used without prompting.

### `octoctl octo chart push`

```bash
octoctl octo chart push [--dry-run] [--remote <name>] [--base <branch>] [--title <t>] [--body <b>] [--draft] <dir>
```

Validates a new `<semver>/r<N>` directory (under `apps/`, at the module root of
a standalone chart repo, or under `octo/` in a vendor repo), pushes it as an
SSH-signed commit on a publish branch, and opens a pull request against the
remote's default branch. `octoctl octo chart merge <pr-id>` then lands it. A
`<dir>` that does not end in `<semver>/r<N>` selects the partitioned monorepo
push described below instead, where `--title` and `--body` do not apply because
each bucket names its own commit and PR.

| Flag              | Default                        | Description                                                                      |
| ----------------- | ------------------------------ | -------------------------------------------------------------------------------- |
| `--dry-run`       | `false`                        | Run all validation, immutability, and signer checks without committing (CI)      |
| `--remote <name>` | `origin`                       | Git remote to check immutability against, push the branch to, and open the PR on |
| `--base <branch>` | remote HEAD                    | PR target branch                                                                 |
| `--title`         | `chore(charts): publish <dir>` | PR title                                                                         |
| `--body`          | validation summary             | PR body                                                                          |
| `--draft`         | `false`                        | Open the PR as a draft                                                           |

Execution steps:

1. Verifies `<version-dir>` ends in a valid `<semver>/r<N>` path inside a CUE
   module (`cue.mod/module.cue`).
2. Loads and validates the CUE package, every extension under `extensions/`, and
   `meta.extensions` keys; for `apps/`, renders and validates every example
   under `examples/` (`*/values.yaml`, `*/compose.yaml`) against the chart.
3. For a `packages/<kind>/<name>/<semver>/r<N>/` version dir, validates it like
   any other chart version (the `ver` package and its `variants`); apps are
   re-validated against the re-pointed `package.cue` when the PR merges.
4. Aborts if `<version-dir>` already exists on the remote base branch (checked
   via the forge contents API when the remote maps to a forge, then with
   `git fetch` + `ls-tree`; hinting `octoctl octo chart copy`).
5. Verifies that `user.signingkey` matches an active key in the repo's
   `signing/` store next to `cue.mod/` (for vendor `octo/` layouts, the module
   path must also equal `<host>/<owner>/<repo>/octo`).
6. Unless `--dry-run` is set, stages _only_ `<version-dir>` in a temporary
   detached worktree (your branch and working tree are never touched), creates
   an SSH-signed commit (`git commit -S`), and pushes it to `octo/<version-dir>`
   with `--force-with-lease`. Re-pushing updates the same branch and PR.
7. Opens the PR via the forge API (GitHub, GitLab, Gitea/Forgejo, Bitbucket
   Cloud through `git-pkgs/forge`). Auth is resolved as `gh auth token` first,
   `GITHUB_TOKEN` second, then `OCTOCOMPOSE_FORGE_TOKEN`/provider tokens.
   Environment tokens go only to well-known forges, or to the host named in
   `OCTOCOMPOSE_FORGE_API`.
   Remotes without a detectable forge get the pushed branch plus a manual-PR
   hint instead.
8. On an interactive terminal, asks whether to delete the local `<version-dir>`
   after the successful push (the signed commit stays on the publish branch);
   piped stdin (CI) never prompts and keeps it.

### Pushing a whole monorepo

```bash
octoctl octo chart push --dry-run .          # a monorepo root, or any dir inside it
octoctl octo chart push .
octoctl octo chart push --draft apps/penpot  # only pending changes under one app
```

A partitioned push collects every pending change under `<dir>` - `git diff`
against the remote base branch, uncommitted edits, and untracked files - and
splits it by ownership: a path under `apps/<name>/` belongs to that app, every
other path (`signing/`, `packages/`, `apps/` itself) to one repo-wide bucket. It
is monorepo-only: a vendor `octo/` module root is refused.

Validation runs once, before anything is committed: the whole module is vetted,
every `<semver>/r<N>` chart version on disk is validated, the local signing key
is checked against `signing/`, and an added app version directory that already
exists on the remote base is rejected (removals are allowed, since immutability
covers additions). `--remote`, `--base`, and `--draft` apply to every bucket.

Each bucket is then committed, pushed, and opened as a PR from a temporary
detached worktree, so your working tree is never touched:

1. The repo-wide bucket goes first, on a fresh `octo/<8-hex>` branch titled
   `chore(charts): repo-wide changes`.
2. Each app follows in name order, on the publish branch of its highest changed
   version directory (`octo/apps/<name>/<semver>/r<N>`, or `octo/apps/<name>`
   when no version directory changed), titled `chore(charts): publish <path>`.
   When the repo-wide PR has a number, each app PR body notes the dependency on
   it.

`--dry-run` prints the buckets, their branches, and the validation result
without committing or pushing. Nothing is deleted locally afterwards: the
post-push "delete this version directory?" question belongs to single-version
pushes.

### `octoctl octo chart merge`

```bash
octoctl octo chart merge [options] <pr-id>
```

Fetches a pull request (`42`, `#42`, or a full PR URL such as
`https://github.com/octocompose/charts/pull/42`) into an isolated temporary
worktree (never mutating your current branch or dirty working tree), validates
immutability, CUE packages, examples, and SSH signing keys, creates an
SSH-signed commit locally, self-verifies it against the root `signing/` store,
and pushes to the target base branch.

After the push, the PR is closed on the forge when possible: `squash` merges
get a comment naming the signed merge commit and a close (the forge cannot
mark them as merged), while `ff` and `merge` are left for the forge to detect
as merged. Close-out is best-effort: a missing token or API failure prints a
warning but never fails the command, because the merge already landed. In a
local checkout whose current branch is the base branch, octoctl then offers to
fast-forward the checkout (`git pull --ff-only`, which never creates commits
and refuses on a dirty or diverged tree); other branches get a hint instead.

| Flag                             | Default                    | Description                                                                                                                                   |
| -------------------------------- | -------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `--repo <host>/<owner>/<repo>`   | _(current repo)_           | Target chart repository when running outside a local checkout (honors `octoctl.repos.rewrite`)                                                |
| `--remote <name>`                | `origin`                   | Git remote name when running inside a local checkout                                                                                          |
| `--base <branch>`                | _(PR base or remote HEAD)_ | Target branch to merge into                                                                                                                   |
| `--strategy <squash\|merge\|ff>` | `squash`                   | Merge strategy (`squash`: single signed commit; `merge`: `--no-ff -S`; `ff`: `--ff-only` requiring all PR commits to be signed by `signing/` keys) |
| `-m`, `--message <msg>`          | _(PR title + `(#<id>)`)_   | Custom commit message for `squash` or `merge`                                                                                                 |
| `--dry-run`                      | `false`                    | Run fetch, merge, immutability, CUE, and signer checks without pushing                                                                        |
| `-y`, `--yes`                    | `false`                    | Skip interactive confirmation prompts (merge summary and pull)                                                                                 |

When a PR modifies files under `packages/`, `octo chart merge` groups the
changes by meaning: a path inside a `<name>/<semver>/r<N>` version dir validates
that dir, the package's own `package.cue` is validated by loading its `pkg`
instance so every tag binding resolves, and any other entry must be a version
dir, `package.cue`, or an allowlisted non-CUE file. Version dirs are immutable
like app releases; only `package.cue` (and friends) may be edited. All `apps/`
charts are re-validated, so a binding that breaks an importer is rejected before
signing and pushing. If the PR touches `signing/`, affected paths and SSH key
SHA-256 fingerprints are highlighted in the confirmation summary.
