# `octo pull`, `octo verify`, `octo upgrade`, and `octo test`

## `octoctl octo pull`

```bash
octoctl octo pull [--repo <host>/<owner>/<repo>] [--cache-dir <dir>]
```

Fetches chart repositories into the local cache (full clone, no checkout) and
verifies their SSH signature chain.

- **Inside a deployment (with `octocompose/sources/`):** First verifies the
  deployment's own chain from genesis, then fetches every pinned repo (or only
  `--repo`), verifies the full `<old-revision>..HEAD` chain of trust against
  the chart's `signing/` tree pinned by `signers-hash` (accepting `signing/`
  updates only in maintainer-signed commits), updates the `signers-hash` pin
  when the tree hash changes, and advances
  `octocompose/sources/<repo>/revision`. The pin update is a signed commit on
  the deployment chain.
- **Standalone (`--repo` with no pinned sources):** Clones/fetches
  `<host>/<owner>/<repo>` into the cache and verifies its branch `HEAD` against
  the repo's own root `signing/` store (self-anchored chain from genesis).

| Flag                           | Description                                                             |
| ------------------------------ | ----------------------------------------------------------------------- |
| `--repo <host>/<owner>/<repo>` | Filter to one pinned source, or pull an arbitrary chart repo standalone |
| `--cache-dir <dir>`            | Override local Git chart cache directory (`$OCTOCOMPOSE_CACHE_DIR`)     |

---

## `octoctl octo verify`

```bash
octoctl octo verify [--repo <host>/<owner>/<repo> | <local-path> | --dir <dir>] [--cache-dir <dir>]
```

Verifies SSH signatures and pinned chart paths.

- **Inside a deployment (with `octocompose/sources/`):** Runs **offline**
  against the local cache: verifies the pinned `revision` commit against the
  chart's `signing/` tree pinned by `signers-hash` and confirms that every
  per-target version recorded under `octocompose/targets/*/versions/` exists at
  that revision.
- **Standalone (`--repo` with no pinned sources):** Syncs
  `<host>/<owner>/<repo>` - or a local path, absolute or `./`/`../` relative to
  the cwd, which also covers unpushed local commits - into the cache **with all
  refs (branches and tags)** and verifies **every commit on the first-parent
  chain of every ref** against the signer set active at that commit
  (revocation-cutoff-aware).
  Any unsigned, untrusted, or post-revocation commit fails the run and is named
  by SHA. Afterwards the module as a whole is vetted, then every
  `<semver>/r<N>` chart version at the default-branch tip is CUE-validated and
  every package under `packages/` is validated (its `package.cue` bindings plus
  every version dir) - the same phase order and progress events as `--dir`,
  plus a leading `refs` phase. All output goes through the progress channel
  (stderr): the tree carries the counts (`refs: M refs verified, K active
  key(s)`, `charts: N valid`, `packages: J valid`) and the tip record
  `tip <sha> (<branch>) signed by <role>/<uuid> <fp>` prints as an info line.
  stdout stays empty, and `--progress=quiet` - the default when stderr is not
  a TTY - silences everything, including the tip line.
- **Local module (`--dir`):** Vets a chart module on the working tree - every
  CUE package under it, every `<semver>/r<N>` chart version, and every package
  under `packages/` - with no git or trust checks, since uncommitted work has no
  signatures yet. Mutually exclusive with `--repo`. Output goes through the
  progress channel like `--repo` (phases `module`, `charts`, `packages`, with
  counts in the Done lines); stdout stays empty.

| Flag                           | Description                                                                            |
| ------------------------------ | -------------------------------------------------------------------------------------- |
| `--repo <host>/<owner>/<repo>` | Filter to one pinned source, or verify a chart repo or local path standalone           |
| `--dir <dir>`                  | Vet a local chart module on the working tree (`--repo` and `--dir` cannot be combined) |
| `--cache-dir <dir>`            | Override local Git chart cache directory (`$OCTOCOMPOSE_CACHE_DIR`)                    |

---

## `octoctl octo backup`

Volume backups are currently backed by `incus-compose`'s backup extension;
running `octo backup` against `docker` or `podman` fails with
`operator has no backup extension`.

```bash
octoctl [--target <name>[@<op>]] octo backup <create|list|verify|restore|delete> [engine flags...]
```

Proxies to `incus-compose backup <subcommand>` with the target's rendered
Compose file (`-f`) and remote (`INCUS_REMOTE`), passing output and exit code
straight through. All engine flags (`--name`, `--live`, `--pool`, `--yes`,
`--volume`, `--format`, `--keep-last`, `--dry-run`, `TIMESTAMP`) are forwarded
verbatim.

| Flag                           | Description       |
| ------------------------------ | ----------------- |
| `-t`, `--target <name>[@<op>]` | Target to back up |
| `-o`, `--operator <op>`        | Compose operator  |

```bash
octoctl octo backup create --name pre-maint
octoctl octo backup list --format json
octoctl octo backup verify
octoctl octo backup restore --name pre-maint --yes
octoctl octo backup delete --keep-last 5
```

Deployments opt in or out of automatic pre-upgrade backups with
`x-octocompose.octoctl.backup: auto | off` (default `auto`; also supported in
`~/.config/octocompose/config.yaml`, with deployment overriding global). Running
`octo backup` manually when `backup: off` is set prints a warning and still
executes the command.

---

## `octoctl octo upgrade`

```bash
octoctl [--target <name>[@<op>]] octo upgrade [--to <ver>] [--dry-run] [--no-backup] [--cache-dir <dir>]
```

Steps a chart-backed deployment safely from its current version in
`octocompose/targets/<target>/versions/` to a newer `<semver>/r<N>` version.
With several `x-octocompose.charts` entries, every chart is upgraded in
declaration order (one repo sync and one source pin per repo). Use
`--chart <ref>` to upgrade a single chart instance, e.g.
`octo upgrade --chart example.com/team/charts/apps/immich --to v3.5.0/r1`.

Upgrade is **all-or-nothing**: if any step of any chart fails, every touched
chart's version pin is rolled back to its pre-upgrade version and every written
repo's source pin and signers go back to the old revision and hash. The failure
output names the failing step and states that all pins and signers were
restored, so the deployment is exactly where it was.

| Flag                           | Description                                                                                                                |
| ------------------------------ | -------------------------------------------------------------------------------------------------------------------------- |
| `-t`, `--target <name>[@<op>]` | Target to upgrade                                                                                                          |
| `-o`, `--operator <op>`        | Compose operator                                                                                                           |
| `--to <ver>`                   | Target version (`<semver>` or `<semver>/r<N>`); single chart only (use `--chart` to select one); defaults to latest stable |
| `--chart <ref>`                | Upgrade only the chart instance with this `chart` ref; errors listing the configured charts on no match                    |
| `--dry-run`                    | Preflight-render every step and print the upgrade plan without touching containers or pins                                 |
| `--keep-failed`                | Keep the failed step's rendered build and its decrypted secrets on disk for inspection and print the path                  |
| `--no-backup`                  | Skip taking a pre-upgrade data backup                                                                                      |
| `--cache-dir <dir>`            | Override local Git chart cache directory (`$OCTOCOMPOSE_CACHE_DIR`)                                                        |

### Upgrade lifecycle

1. Verifies the deployment's own chain from genesis, syncs the chart repository,
   and verifies the `<old-revision>..HEAD` SSH signature chain against the
   chart's `signing/` tree pinned by `signers-hash`.
2. Plans the version steps (stepping across intermediate minor/major versions so
   migrations run in order).
3. **Preflight-renders every step** in dry-run mode before touching any
   container or pin. If any step cannot produce a valid `compose.yaml`,
   `octo upgrade` aborts immediately.
4. With `--dry-run`, prints the plan (`v1.0.0/r1 -> v1.2.0/r1 -> v2.0.0/r1`),
   the [lifecycle phases](../chart-maintainers.md#lifecycle-phases-lifecyclecue)
   the upgrade would run, and any chart-declared warnings, deprecations, or info
   messages, then exits.
5. Otherwise, updates `octocompose/sources/` (including `signers-hash`), then
   for each step:
   - Updates `octocompose/targets/<target>/versions/`.
   - Renders the step into `builds/<target>.new/`, runs the chart's
     `pre-upgrade` steps from that build, takes one pre-upgrade data backup
     (`backup create --name <target>-<timestamp>`) before the first deploy
     unless `--no-backup` or `backup: off` is set (engines without the extension
     print a warning and continue), then runs `up -d --remove-orphans` from it
     via the selected operator, swapping it into `builds/<target>/` only once
     that succeeds, and prints any chart messages for that step.
   - If a step fails, its build cannot be swapped in, or the upgrade is
     interrupted (`Ctrl-C`, `SIGTERM`), rolls back everything written so far:
     every touched
     chart's version pin to its pre-upgrade version, every written repo's source
     pin and signers to the old revision and hash, stops services and restores
     the pre-upgrade data backup if one was taken
     (`backup restore --name <name> --yes`), and then re-renders and redeploys
     the build those restored pins produce, so `builds/<target>/` and the
     running instances match the restored pins (all-or-nothing). A rollback
     deploy that fails as well is reported, not retried, and its instances may
     stay mixed until the next `octo up`.
6. After the last chart's last step is swapped in, runs the deployment's
   `post-upgrade` steps once, from the build that swap left live. A failing
   `post-upgrade` step stops the command and reports the step and its phase
   file; the upgrade itself stays applied, with nothing rolled back.

### Step gating (`when`)

Steps can declare `when` predicates (see
[Step gating](../chart-maintainers.md#step-gating-when)) that the upgrade
evaluates at render time. Preflight step renders, apply step renders, and the
final combination render carry `from`/`to` for the chart whose version steps,
so `major-upgrade` and `minor-upgrade` predicates evaluate against the version
transition. Rollback, backup, current-state, and post-upgrade renders carry no
context, so version-gated steps never run there.

`--force` sets the manual context on every render. With version steps planned,
manual-gated steps join the phase files. With no version steps (already up to
date), `--force` still renders and runs `pre-upgrade`/`post-upgrade` phases -
the manual out-of-band migration run.

## `octoctl octo test`

```bash
octoctl [--target <name>[@<op>]] octo test [--json] [--verbose]
```

Runs the deployment's `test` lifecycle phase against the running stack. Every
step runs: a passing step prints `ok <address>`, a failing step prints its
captured output and exit code. Test steps run with `--no-deps` - a test
observes the deployment, it does not create it - so the command refuses when
the project is not up rather than starting it to answer a different question.

Exit codes, for CI:

| Code | Meaning                                                           |
| ---- | ----------------------------------------------------------------- |
| 0    | Every test step passed, or the deployment declares no test steps   |
| 1    | At least one test step failed; every step still ran                |
| 2    | Refused: the project is not up on the target                       |

| Flag                           | Description                                               |
| ------------------------------ | --------------------------------------------------------- |
| `-t`, `--target <name>[@<op>]` | Target to test                                             |
| `-o`, `--operator <op>`        | Compose operator                                          |
| `--json`                       | Emit `{"steps": [{"name", "ok", "exit", "output"}]}`       |
| `--verbose`                    | Stream every step's output as it runs                     |
