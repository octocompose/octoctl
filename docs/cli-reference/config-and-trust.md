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

Manages the deployment repository's own SSH signer keys under `signing/`
(`signing/<role>/<uuid>/<version>/key.pub`). Deployments are git repositories
from day 0: every change these commands make is a signed commit on the
deployment chain, and store edits require an active maintainer key.

### `octoctl octo trust add <source>`

Adds one or more SSH public keys to the deployment's `signing/` store and
commits the store edit. `<source>` may be:

- `github:<username>` - fetches signing keys from GitHub's
  `/users/{username}/ssh_signing_keys` (token from `gh auth token`,
  `GITHUB_TOKEN`, or `OCTOCOMPOSE_FORGE_TOKEN`; API base overridable with
  `OCTOCOMPOSE_GITHUB_API`).
- A path to a local `.pub` file.
- A raw OpenSSH public key string.

| Flag                | Description                                  |
| ------------------- | -------------------------------------------- |
| `--role <role>`     | `signer` (default) or `maintainer`            |

### `octoctl octo trust remove <fingerprint-or-uuid>`

Revokes a deployment signer with a time-bounded cutoff (expiry file) and
commits the store edit. The key stays valid for historical commits at or
before the cutoff. A cutoff before a commit the key already signed is refused:
that commit would no longer verify.

| Flag              | Description                                                        |
| ----------------- | ------------------------------------------------------------------ |
| `--until <time>`  | RFC 3339 cutoff datetime (default: UTC now)                         |
| `--reason <text>` | Optional single-line reason written to line 2 of the expiry file   |

### `octoctl octo trust list`

Lists the deployment's own signer keys at HEAD: role, UUID, version,
SHA-256 fingerprint, comment, and status (`active` or
`revoked until <RFC3339>`).

---

## `octoctl octo chart revoke`

```bash
octoctl octo chart revoke [options] <signer-or-fingerprint>
```

Maintainer helper for chart repositories: validates `--until` against the
repository's `signing/` chain of trust, prints an impact summary (valid vs
invalidated commits and affected `apps/` releases), writes an `expiry` file next
to the key's `key.pub`, and creates an SSH-signed commit ready for 4-eye PR
review. The target is a `SHA256:<fingerprint>` or a `role/uuid[/version]` path.

| Flag                | Description                                                                   |
| ------------------- | ----------------------------------------------------------------------------- |
| `--until <RFC3339>` | Cutoff datetime in RFC 3339 (normalized to UTC); defaults to current UTC time |
| `--reason <text>`   | Optional single-line revocation reason written to line 2                      |
| `--dir <path>`      | Chart repository root directory (default: current directory)                  |
| `--dry-run`         | Run all checks and print impact summary without writing or committing         |
| `--no-commit`       | Write expiry file(s) without staging or running `git commit -S`               |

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
