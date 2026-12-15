---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Inspect and diff rendered Compose files, manage trusted SSH signers, revoke chart signers, and self-update octoctl.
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
secrets or invoking the Compose engine. All subcommands accept `-t/--target` and
`-o/--operator`.

### `octoctl octo config validate [--json]`

Evaluates your Compose file, engine overlay (or `compose.cue`), chart schema,
and registry rewrites, and verifies everything is concrete and valid against the
embedded Compose Specification schema. Chart-declared warnings, deprecations,
and info messages print to stdout after the validation verdict.

With `--json`, emits structured output (including `warnings`, `deprecations`,
and `info` arrays when present, with no human lines on stdout):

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
secrets are **never** decrypted or printed. Chart messages print to stderr so
stdout remains pure YAML.

### `octoctl octo config diff`

Prints a unified diff between the last rendered
`builds/<target>/<project>/compose.yaml` on disk and the newly rendered
configuration (also in dry mode with secrets unexpanded). Chart messages print
to stderr so stdout remains a clean diff.

---

## `octoctl octo trust`

Manages pinned SSH signing public keys under `octocompose/signers/<repo>/`,
keeping trust domains isolated per chart repository.

### `octoctl octo trust add <repo> <source>`

Pins one or more SSH public keys for `<repo>` (e.g.
`github.com/octocompose/charts`). `<source>` may be:

- `github:<username>` - fetches signing keys from GitHub's
  `/users/{username}/ssh_signing_keys`, prints fingerprints for confirmation,
  and saves one `.pub` file per key.
- A path to a local `.pub` file.
- A raw OpenSSH public key string.

| Flag               | Description                                                                    |
| ------------------ | ------------------------------------------------------------------------------ |
| `--name <relpath>` | Relative `.pub` path under `octocompose/signers/<repo>/` (file/string sources) |
| `-y`, `--yes`      | Skip interactive fingerprint confirmation prompt (`github:<username>`)         |

### `octoctl octo trust remove <repo> <signer>`

Removes a signer `.pub` file (and its `.pub.revoked` sidecar if present) or user
directory under `octocompose/signers/<repo>/`.

### `octoctl octo trust list [repo]`

Lists trusted signers, their SHA-256 fingerprints, and status (`active` or
`revoked until <RFC3339>`) across all repos or for a single `[repo]`.

---

## `octoctl octo chart revoke`

```bash
octoctl octo chart revoke [options] <signer-or-fingerprint>
```

Maintainer helper for chart repositories: validates `--until` against the
repository's `signers/` chain of trust, prints an impact summary (valid vs
invalidated commits and affected `apps/` releases), writes `<key>.pub.revoked`,
and creates an SSH-signed commit ready for 4-eye PR review.

| Flag                | Description                                                                   |
| ------------------- | ----------------------------------------------------------------------------- |
| `--until <RFC3339>` | Cutoff datetime in RFC 3339 (normalized to UTC); defaults to current UTC time |
| `--reason <text>`   | Optional single-line revocation reason written to line 2                      |
| `--dir <path>`      | Chart repository root directory (default: current directory)                  |
| `--dry-run`         | Run all checks and print impact summary without writing or committing         |
| `--no-commit`       | Write `.pub.revoked` file(s) without staging or running `git commit -S`       |

---

## `octoctl octo self-update`

```bash
octoctl octo self-update [--draft] [--pre-release]
```

Replaces the running `octoctl` binary in place with the latest GitHub release
from `octocompose/octoctl`. Only registered when the binary's directory is
writable and the version is not `latest`.

| Flag            | Env var                               | Description            |
| --------------- | ------------------------------------- | ---------------------- |
| `--draft`       | `OCTOCOMPOSE_SELF_UPDATE_DRAFT`       | Include draft releases |
| `--pre-release` | `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | Include pre-releases   |

Every update is verified before the running binary is replaced: `octoctl` reads
the release's `checksums.txt` and compares the sha256 of the downloaded archive
against the line for that archive. A release that publishes no `checksums.txt`
is refused, and so is a checksum that does not match - either way the binary is
left untouched. The checksum covers the published archive (`.tar.gz` or `.zip`),
not the unpacked binary.

Provenance is a separate question and is not verified in-process. To check where
an archive was built:

```bash
gh attestation verify octoctl_<version>_<os>_<arch>.tar.gz --repo octocompose/octoctl
```

Archive names carry the bare version, so `octoctl_1.0.0_linux_amd64.tar.gz`,
never `v1.0.0`.

Set `GITHUB_TOKEN` to raise the unauthenticated 60 requests per hour limit.
Seeing draft releases needs a token with push access to the repository.
