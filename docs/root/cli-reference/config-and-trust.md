---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Inspect and diff rendered Compose files, manage trusted SSH signers, sync GitHub collaborators, and self-update octoctl.
editor: markdown
published: true
tags: []
title: config, trust and self-update
leafwiki_id: octoCli03
leafwiki_title: config, trust and self-update
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# `octo config`, `octo trust`, `octo chart`, and `octo self-update`

## `octoctl octo config`

Inspect and validate the merged configuration for a target without decrypting
secrets or invoking the Compose engine. All subcommands accept `-t/--target`
and `-o/--operator`.

### `octoctl octo config validate [--json]`

Evaluates your Compose file, engine overlay (or `compose.cue`), chart schema,
and registry rewrites, and verifies everything is concrete and valid against
the embedded Compose Specification schema.

With `--json`, emits structured output:

```json
{
  "valid": true,
  "target": "default@incus",
  "project": "my-penpot"
}
```

### `octoctl octo config show`

Renders the merged `compose.yaml` (with explicit `name:`, rewritten image
references, and normalized host paths) to stdout. Runs in dry mode so `.age`
secrets are **never** decrypted or printed.

### `octoctl octo config diff`

Prints a unified diff between the last rendered
`builds/<target>/<project>/compose.yaml` on disk and the newly rendered
configuration (also in dry mode with secrets unexpanded).

---

## `octoctl octo trust`

Manages pinned SSH signing public keys under
`octocompose/signers/<repo>/`, keeping trust domains isolated per chart
repository.

### `octoctl octo trust add <repo> <source>`

Pins one or more SSH public keys for `<repo>` (e.g.
`github.com/octocompose/charts`). `<source>` may be:

- `github:<username>` — fetches signing keys from GitHub's
  `/users/{username}/ssh_signing_keys`, prints fingerprints for confirmation,
  and saves one `.pub` file per key.
- A path to a local `.pub` file.
- A raw OpenSSH public key string.

| Flag | Description |
| --- | --- |
| `--name <relpath>` | Relative `.pub` path under `octocompose/signers/<repo>/` (file/string sources) |
| `-y`, `--yes` | Skip interactive fingerprint confirmation prompt (`github:<username>`) |

### `octoctl octo trust remove <repo> <signer>`

Removes a signer `.pub` file or user directory under
`octocompose/signers/<repo>/`.

### `octoctl octo trust list [repo]`

Lists trusted signers and their SHA-256 fingerprints across all repos or for a
single `[repo]`.

---

## `octoctl octo chart signers sync`

```bash
octoctl octo chart signers sync --github <owner>/<repo> [--dir <path>]
```

Maintainer helper for chart repositories: queries GitHub push-access
collaborators (`GITHUB_TOKEN` required for private or collaborator endpoints)
and their SSH signing keys, then replaces the repo's root `signers/` directory
with one `.pub` file per key. Commit the resulting changes with `git commit -S`.

| Flag | Description |
| --- | --- |
| `--github <owner>/<repo>` | Required. GitHub repository in `owner/repo` format |
| `--dir <path>` | Chart repository root directory (default: current directory) |

---

## `octoctl octo self-update`

```bash
octoctl octo self-update [--draft] [--pre-release]
```

Replaces the running `octoctl` binary in place with the latest GitHub release
from `octocompose/octoctl`. Only registered when the binary's directory is
writable and the version is not `latest`.

| Flag | Env var | Description |
| --- | --- | --- |
| `--draft` | `OCTOCOMPOSE_SELF_UPDATE_DRAFT` | Include draft releases |
| `--pre-release` | `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | Include pre-releases |
