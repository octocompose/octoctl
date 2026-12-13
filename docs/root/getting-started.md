---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Build octoctl from source, initialize a chart-backed deployment, and run a standalone compose.yaml stack.
editor: markdown
published: true
tags: []
title: Getting Started
leafwiki_id: octoStart
leafwiki_title: Getting Started
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Getting Started

## Prerequisites

- At least one supported Compose runtime installed and reachable:
  - `incus-compose` (preferred when available)
  - `nerdctl` (`nerdctl compose`)
  - `podman` (`podman compose`)
  - `docker` (`docker compose`)

Git operations (clone, fetch, push, signed commits) run in-process via a Go
library; the `git` binary is not required at runtime. You still need Git config
for SSH signing when authoring charts - see
[Chart Maintainers](/chart-maintainers).

## Install

Download the archive for your platform from the
[releases page](https://github.com/octocompose/octoctl/releases), then put the
binary on your `$PATH`:

```bash
curl -fsSLO https://github.com/octocompose/octoctl/releases/download/v<version>/octoctl_<version>_linux_amd64.tar.gz
tar -xzf octoctl_<version>_linux_amd64.tar.gz
install -m 0755 octoctl ~/.local/bin/octoctl
```

`octoctl octo self-update` replaces that binary in place once a newer release is
published. Building from source stays available and needs `go`:

```bash
git clone https://github.com/octocompose/octoctl.git
cd octoctl
just build
```

Verify the binary and auto-detected engine:

<!-- doctest:version -->

```bash
octoctl --version
```

`octoctl` prints its own version followed by the selected Compose engine's
version output.

Optionally install shell completion (see the [CLI Reference](/cli-reference)):

```bash
source <(octoctl completion bash)
```

From here, either initialize a deployment from a signed chart, or run the
`compose.yaml` you already have. The chart path is the one that gives you
versioned stacks, typed values, and managed secrets.

## Chart-backed deployment

To deploy from a signed Git CUE chart repository:

<!-- doctest:chart -->

```bash
octoctl octo init octocompose.dev/v1/apps/penpot@v2.19.5/r2 ./my-penpot
```

`octo init` walks you through:

1. Cloning the chart repo into the local blobless sparse cache and verifying its
   SSH-signed HEAD commit against the repo's root `signers/`.
2. Prompting (TOFU) to pin those signers under `octocompose/signers/<repo>/`.
3. Choosing `yaml` (`compose.yaml`, default) or `cue` (`compose.cue`), project
   name, and Compose operator (running the operator's `Init` prompt, e.g. Incus
   remote or Docker context).
4. Prompting for required `values:` fields from the chart's CUE schema and
   emitting defaults as commented documentation.
5. Generating or prompting for chart-defined secrets and encrypting them into
   `octocompose/secrets/*.age` (when recipients are configured).
6. Writing `.gitignore` (ignoring `builds/` and `octocompose/` by default).

Pass `--yes` to take every default, or `--values <file>` to answer from a file
instead of the prompts; the examples on the [home page](/home) use `--yes`. Then
validate and start the stack:

<!-- doctest:chart -->

```bash
cd ./my-penpot
octoctl octo config validate
octoctl up -d
```

### Vendor repos hosting their chart under `octo/`

Vendors keep their whole chart module in one `octo/` directory at the repo root,
leaving their own tree untouched. Consuming such a chart works the same way; use
the `octo` subpath in the ref, or a bare ref which resolves into the `octo/`
namespace automatically:

```bash
octoctl octo init github.com/immich-app/immich/octo@v3.4.2/r1 ./my-immich
# equivalent bare form:
octoctl octo init github.com/immich-app/immich@v3.4.2 ./my-immich
```

Hosts that are not known forges can advertise a vanity spelling with a
`?octo-get=1` meta tag (Go-style), e.g.
`octocompose.dev/v1/apps/immich@v3.4.2/r1` resolves to the canonical repo and
shares its pins and signers - see
[Charts and Trust](/charts-and-trust#vanity-refs-octo-get1).

To author a chart inside your own repository, scaffold the `octo/` module root
with `octoctl octo chart init --vendor .` and publish versions with
`octoctl octo chart push octo/v3.4.2/r1` - see
[Chart Maintainers](/chart-maintainers) for the full vendor workflow.

## Standalone mode (plain `compose.yaml`, optional)

You do not need a CUE chart to start using `octoctl`. In any directory with a
`compose.yaml`, `compose.yml`, `docker-compose.yaml`, or `docker-compose.yml`:

<!-- doctest:file compose.yaml -->

```yaml
services:
  app:
    image: docker.io/library/alpine:3.20
    command: ["sleep", "infinity"]
```

<!-- doctest:standalone -->

```bash
# Validate against the embedded Compose Spec schema
octoctl octo config validate

# Inspect the rendered compose.yaml (secrets stay redacted)
octoctl octo config show

# Render builds/<target>/<project>/compose.yaml and start the stack
octoctl up -d

# Standard Compose commands pass straight through
octoctl ps
octoctl logs -f
octoctl down
```

To add engine-specific overrides without touching your base file, create a
`<stem>.<operator>.<ext>` overlay such as `compose.incus.yaml` or
`compose.podman.yaml`, then run:

```bash
octoctl --operator podman up -d
```

## Next steps

- Review all `octoctl octo` commands in the [CLI Reference](/cli-reference).
- Learn how overlays, `compose.cue`, and registry rewrites work in
  [Configuration](/configuration).
- Set up encrypted `.age` secrets and per-target keys in [Secrets](/secrets).
