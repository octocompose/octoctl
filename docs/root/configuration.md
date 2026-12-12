---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: File discovery, top-level x-octocompose schema, per-engine overlays, compose.cue, registry/repo rewriting, and rendered build output.
editor: markdown
published: true
tags: []
title: Configuration
leafwiki_id: octoConf1
leafwiki_title: Configuration
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Configuration

Every `octoctl` deployment uses standard Compose filenames with all OctoCompose
settings tucked under a top-level `x-octocompose:` block - keeping every YAML
file 100% valid against the standard Compose Specification JSON Schema in
editors and YAML LSPs.

## File discovery

In your deployment directory, `octoctl` discovers input files in standard
Compose order:

1. `compose.yaml`
2. `compose.yml`
3. `docker-compose.yaml`
4. `docker-compose.yml`
5. `compose.cue` (opt-in CUE configuration)

### Per-engine YAML overlays

When using YAML, `octoctl` automatically overlays `<stem>.<operator>.<ext>` on
top of the base file when present - for example `compose.incus.yaml`,
`compose.podman.yaml`, `docker-compose.docker.yaml`, or `compose.nerdctl.yaml`.

Overlay merging uses explicit override semantics: maps merge recursively, while
scalars and lists replace cleanly (no implicit list concatenation).

### Local YAML fragments (`include:`)

To split user-owned overrides or extra local services across multiple YAML
files, use standard Compose Spec `include:` in `compose.yaml` (or in an operator
overlay):

```yaml
name: my-cloud

include:
  - ./monitoring.yaml
  - path: ./local-overrides.yaml

x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/opencloud
```

- Supports string entries (`- ./extra.yaml`) and object entries with `path:`
  (string or list of strings). Unsupported Compose Spec object keys (`env_file`,
  `project_directory`) fail explicitly.
- Nested `include:` paths resolve relative to the including file, and all
  included files must remain inside the deployment directory (cycles and
  `..`/symlink escapes are rejected).
- Merge order: included files in order -> `compose.yaml` ->
  `<stem>.<operator>.yaml`, so the main file overrides includes and the operator
  overlay wins last. `include:` is stripped from rendered
  `builds/<target>/<project>/compose.yaml` output.

### Multi-target `compose.cue`

For multi-target fleets where target-specific values (domains, replicas,
profiles) vary across `dev`, `staging`, and `prod`, choose `--format cue` during
`octo init` (or write `compose.cue`). `octoctl` loads `compose.cue` with CUE
build tags `<target-name>` and `<operator>` active so `@if(prod)` and
`@if(incus)` work natively.

## Top-level `x-octocompose` block

> **Breaking change:** the former single-chart keys `x-octocompose.chart`,
> `x-octocompose.values`, and `x-octocompose.extensions` were replaced by the
> `charts:` list below. A deployment still using them fails validation with a
> message showing the exact rewrite.

```yaml
name: my-penpot

x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/penpot
      extensions:
        - collabora
        - web/drawio
      values:
        public_uri: https://penpot.example.com
  octoctl:
    operator: incus
    registries:
      rewrite:
        docker.io: harbor.example.com/dockerhub-proxy
        ghcr.io: harbor.example.com/ghcr-proxy
        docker.io/penpotapp/backend: ghcr.io/myorg/penpot-backend
    repos:
      rewrite:
        github.com/octocompose/charts: git.internal/mirrors/octocompose-charts.git
    age:
      recipients:
        - age1...
      identities:
        - ~/.config/octocompose/identities/default.key
```

| Field     | Purpose                                                                                          |
| --------- | ------------------------------------------------------------------------------------------------ |
| `charts`  | Ordered list of chart instances (see below). Omit for standalone mode.                           |
| `octoctl` | Per-deployment `octoctl` runtime settings; overrides global `~/.config/octocompose/config.yaml`. |

The `octoctl` block also activates [features](/features) per operator and
context under `octoctl.features:`.

Each `charts` entry has:

| Field        | Purpose                                                                  |
| ------------ | ------------------------------------------------------------------------ |
| `chart`      | Chart reference (local path `./...`, `../...`, `/...` or Git chart ref). |
| `extensions` | Optional list of chart extensions from `<chart>/extensions/` to enable.  |
| `values`     | Map unified against that chart's own `values:` CUE schema.               |

A deployment can list several charts; each is evaluated on its own with its own
`values`, and their Compose output unifies at the top level. A name defined by
two chart instances (service, network, volume, secret, ...) is an error that
names both `charts[i]` entries. Chart authors isolate instances through
`values.prefix` (every `charts/` app defaults one).

## Global configuration

Optional user-wide defaults live at `~/.config/octocompose/config.yaml` and
accept the same `#Octoctl` keys (`operator`, `registries.rewrite`,
`repos.rewrite`, `age.recipients`, `age.identities`). Per-deployment
`x-octocompose.octoctl` settings merge over global defaults.

## Registry and Git repo rewriting

### `octoctl.registries.rewrite`

Rewrites container image references across all services without requiring root
access to edit daemon configs:

- **Normalization first:** Shorthand Docker Hub refs normalize before matching
  (`postgres:15` -> `docker.io/library/postgres:15`, `penpotapp/backend:2.19.5`
  -> `docker.io/penpotapp/backend:2.19.5`).
- **Longest-prefix wins:** A rule for `docker.io/penpotapp/backend` overrides a
  broader `docker.io` rule.
- **IPv6 and loopback safe:** Bracketed IPv6 registries
  (`[2001:db8::1]:5000/...`) are parsed safely, and loopback registries
  (`localhost`, `127.0.0.1`, `[::1]`) are never rewritten.
- **Per-service opt-out:** Set
  `services.<name>.x-octocompose.registry-rewrite: false` to exempt a single
  service.

Rewritten image references are visible in `octoctl octo config show` and
`octoctl octo config diff`.

### Mirrors and pull-through caches

A rewrite rule is a literal prefix swap on the normalized reference, so the
mirror either serves the identical repository path or each path is mapped:

```yaml
registries:
  rewrite:
    # Path-preserving mirror (Harbor project proxy, registry:2 pull-through):
    docker.io: harbor.example.com/dockerhub-proxy
    # -> harbor.example.com/dockerhub-proxy/library/postgres:15.20

    # Per-path mirror (a project republishing under its own namespace):
    docker.io/library/postgres: ghcr.io/myorg/postgres
    docker.io/library/redis:    ghcr.io/myorg/redis
```

- **Docker Hub official images are `docker.io/library/<image>`.** A bare
  `docker.io: ghcr.io` rule asks for `ghcr.io/library/postgres:...`, which only
  resolves if that namespace is really republished there.
- **Nothing is verified.** Rules are a string map: tags are not checked against
  the mirror, so a stale or partial mirror fails at pull time. Pinning by digest
  in `values.image` / chart image refs is the only guarantee the mirror serves
  identical content.
- **Charts need no change.** Rewriting applies to `services.*.image` of the
  merged deployment, so chart- and `packages/library/`-pinned references are
  covered. Baking a mirror into charts instead means a new `<semver>/r<N>`
  version dir for `apps/` charts and library packages alike (version dirs are
  immutable; only a package's `package.cue` is edited in place).
- **Local caches are not exempt from being a target.** Only loopback _sources_
  are skipped, so rewriting `docker.io` to a local pull-through registry caches
  every pull while upstream tags stay unrewritten.

### `octoctl.repos.rewrite`

Redirects Git chart fetches to an internal mirror (for example
`git.internal/mirrors/octocompose-charts.git`) without altering commits, so
upstream SSH commit signatures still verify against pinned
`octocompose/signers/<repo>/` keys.

## Render pipeline and build output

On every `deploy` or `render` command, `octoctl` compiles your deployment into
`builds/<name>@<operator>/<project>/`:

```text
builds/
  default@incus/
    my-penpot/
      compose.yaml       # complete Compose-Spec file (explicit name:, registries rewritten, x-octocompose metadata kept)
      secrets/           # decrypted runtime secret files (mode 0600)
```

- Relative host bind-mount sources (`services.*.volumes`), `env_file`,
  `build.context`, and `configs.*.file` are normalized to absolute paths against
  your deployment root (`cwd`).
- Engine extensions such as `x-incus` are preserved; `meta` and `values` are
  stripped; `x-octocompose` metadata is kept.
- `compose.yaml` is written atomically (temp file + rename), and stale sibling
  project directories under `builds/<target>/` are cleaned.
- `builds/` is always gitignored.
