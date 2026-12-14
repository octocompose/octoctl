---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: A drop-in Compose wrapper adding CUE charts, age-encrypted secrets, registry rewriting, and safe stepped upgrades across Incus, Podman, and Docker.
editor: markdown
published: true
tags: []
title: Home
leafwiki_id: octoHome1
leafwiki_title: Home
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# octoctl

`octoctl` is the CLI for [OctoCompose](https://octocompose.dev/): a drop-in
wrapper for your existing `compose.yaml` that adds CUE charts, `age`-encrypted
secrets, registry and Git repo rewriting, and a safe stepped upgrade lifecycle
on top of the Compose runtimes you already use - `incus-compose`,
`podman compose`, and `docker compose`.

Start from a signed chart. `octo init` checks the chart out, verifies its SSH
signatures, prompts for the chart's `values:`, writes the secrets, and lays out
the deployment:

```bash
octoctl octo init octocompose.dev/v1/apps/penpot@v2.19.5/r2 ./my-penpot --yes
cd my-penpot && octoctl up -d
```

`--yes` takes every prompt's default; drop it to answer the chart's `values:`
yourself. A chart is optional though - if you already have a `compose.yaml`,
skip init:

```bash
octoctl up -d
```

Either way you end up with a standard Compose file, running unchanged - here
with a few answers filled in:

```yaml
name: my-penpot

x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/penpot/v2.19.5/r2
      values:
        public_uri: https://penpot.example.com
        smtp:
          enabled: true
          host: mail.example.com
          from: penpot@example.com
```

`octoctl` compiles charts, overlays, registry rewrites, and secrets into a
self-contained directory at `builds/<name>@<operator>/<project>/` and hands the
generated `compose.yaml` directly to the selected Compose engine.

```mermaid
flowchart LR
    subgraph IN["Committed inputs"]
        direction TB
        CF["compose.yaml / compose.cue<br/>+ compose.&lt;op&gt;.yaml overlay"]
        CH["Signed Git CUE chart<br/>(optional)"]
        SE["octocompose/secrets/*.age<br/>(root or per-target)"]
    end

    IN --> OC[octoctl]
    OC --> B

    subgraph B["builds/&lt;target&gt;/&lt;project&gt;/ (gitignored)"]
        direction TB
        OUT[compose.yaml]
        DEC["secrets/&lt;name&gt;"]
    end

    B --> ENG["incus-compose / podman / docker"]
```

## Features

### Drop-in Compose wrapper

Everything except `octoctl octo ...` and the leading `-t/--target` and
`-o/--operator` flags reaches your Compose engine verbatim - including `up -d`,
`down`, `logs -f`, `exec`, `run --rm -- bash`, and top-level
`--help`/`--version`. See the [CLI Reference](/cli-reference).

### Chart-backed or standalone

Add a signed CUE chart when you want versioned vendor stacks with typed
`values:` schemas - `octo init` writes the `x-octocompose.charts` block for you.
`x-octocompose.charts` is optional: point `octoctl` at a plain `compose.yaml` to
get `.age` secrets, per-engine `<stem>.<operator>.yaml` overlays, and
`registries.rewrite` immediately. See [Configuration](/configuration).

### Multi-engine and multi-target

Three Compose engines are compiled directly into `octoctl`: `incus`, `podman`,
and `docker`. Deploy the same repository to `default@podman`, `staging@incus`,
and `prod@incus` with isolated target state, secrets, and chart versions. See
[Operators and Targets](/operators-and-targets).

### Encrypted secrets

Drop `<name>.age` files into `octocompose/secrets/` or
`octocompose/targets/<target>/secrets/`. `octoctl` auto-detects `.age`
extensions, decrypts natively in Go via `filippo.io/age`, and never prints
plaintext in `octo config show` or `octo config diff`. See [Secrets](/secrets).

### Signed Git charts and stepped upgrades

Charts live in plain Git repositories verified with SSH-signed commits - no OCI
chart registry and no GPG. `octoctl octo upgrade` walks `<semver>/r<N>`
releases, preflight-rendering every step before touching a single container. See
[Charts and Trust](/charts-and-trust).

## Quick Start

See [Getting Started](/getting-started) for building from source, initializing a
chart-backed deployment, and running a standalone stack.

```bash
# From a signed chart (writes compose.yaml, targets, and secrets)
octoctl octo init octocompose.dev/v1/apps/penpot@v2.19.5/r2 ./my-penpot --yes
cd my-penpot && octoctl up -d

# Standalone: a plain compose.yaml is enough
octoctl up -d
octoctl ps
octoctl octo config show
octoctl down
```

## Documentation map

| Section                                         | What it covers                                                               |
| ----------------------------------------------- | ---------------------------------------------------------------------------- |
| [Getting Started](/getting-started)             | Building `octoctl`, chart-backed and standalone walkthroughs                 |
| [CLI Reference](/cli-reference)                 | Command routing, global flags, and every `octoctl octo` command              |
| [Configuration](/configuration)                 | File discovery, `x-octocompose`, overlays, `compose.cue`, and rewrites       |
| [Operators and Targets](/operators-and-targets) | Engine drivers, 5-step resolution, target vars, and remote engines           |
| [Features](/features)                           | Reusable CUE feature packages applied as Compose overlays                    |
| [Secrets](/secrets)                             | `.age` auto-detection, per-target lookup, recipients, and identities         |
| [Charts and Trust](/charts-and-trust)           | Monorepo layout, `<semver>/r<N>` immutability, SSH signers, and cache        |
| [Chart Maintainers](/chart-maintainers)         | Authoring, `@init(...)` defaults, versioning, signing, and publishing charts |
| [Environment Variables](/environment-variables) | Complete reference of `OCTOCOMPOSE_*` and engine env vars                    |
| [FAQ](/faq)                                     | Engine differences: healthchecks, `service_healthy`, init prompts            |
| [Specs](/specs)                                 | Specs in development: the control-plane stack, SSH auth, and the Git tree    |

## Contributing

Bug reports, fixes, and pull requests are welcome at
[github.com/octocompose/octoctl](https://github.com/octocompose/octoctl). Read
[CONTRIBUTING.md](https://github.com/octocompose/octoctl/blob/main/CONTRIBUTING.md)
before opening a PR.
