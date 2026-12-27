# octoctl

`octoctl` is the CLI for [OctoCompose](https://octocompose.dev/): a drop-in
wrapper for your existing `compose.yaml` that adds CUE charts, encrypted
secrets, registry rewriting, and a safe upgrade lifecycle on top of the
Compose runtimes you already run - `incus-compose`, `podman compose`, and
`docker compose`.

Start from a signed chart. `octo init` checks the chart out, verifies its SSH
signatures, prompts for the chart's `values:`, writes the secrets, and lays out
the deployment:

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-app --yes
cd my-app && octoctl up -d
```

`--yes` takes every prompt's default; drop it to answer them yourself, or pass
`--values <file>`. A chart is optional though - if you already have a
`compose.yaml`, skip init and run `octoctl up -d`.

Either way `octoctl` renders `builds/<target>@<operator>/<project>/compose.yaml`
and hands it to the selected engine, and your file stays a plain Compose file:

```yaml
name: my-app

x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/penpot/v2.19.5/r2
      values:
        public_uri: https://penpot.example.com
```

## Why octoctl?

Point it at the `compose.yaml` you already have and keep running it on
whichever Compose engine you want.

- Drop-in: `octoctl up -d`, `octoctl run --rm -- bash`,
  `octoctl --target prod@incus --foo=bar up` - no `--` separator, no flag
  relearning (what is and isn't forwarded: see "Command surface" below)
- Switch engines per target (`default@incus`, `prod@podman`) from one repo,
  with automatic `<stem>.<operator>.yaml` overlays
- Charts and trust distributed as plain Git repos with SSH-signed commits
  (including FIDO2 hardware keys) - no registry, no GPG, one `.pub` file per
  signer

## Command surface: what reaches the engine

Only two things are intercepted by `octoctl` itself:

- **`octoctl octo ...`** - the `octo` subcommand is reserved for OctoCompose
  management commands (`init`, `push`, `pull`, `verify`, `upgrade`, `config`,
  `trust`, `chart`, `self-update`). It never reaches the Compose engine, so engine subcommands
  named `octo` would collide - none of the three engines has one.
- **Leading global flags** - `-t/--target`, `-o/--operator` (and the
  `OCTOCOMPOSE_TARGET`/`OCTOCOMPOSE_OPERATOR` env vars) must appear before
  the Compose command. They are consumed by `octoctl` and are **not
  forwarded** to the engine.

Everything else is forwarded verbatim to the selected engine, including
top-level `--help`/`--version` and any flag after the subcommand.

- To pass an engine flag that is spelled like a global option, place it after
  the subcommand: `octoctl up --target x` reaches the engine unchanged.

## Features

**Drop-in.** Everything except `octoctl octo ...` and the leading global
flags reaches the engine verbatim (see "Command surface").

**Charts.** Vendor charts are CUE packages pinned under
`octocompose/sources/` and verified against SSH signatures; users override
with plain `values:` in their compose file.

**Secrets.** A Compose `secrets:` entry with `file: ./secrets/<name>`:

- resolves per-target `octocompose/targets/<target>@<op>/secrets/<name>`
  first, then root `secrets/<name>` - `prod@incus` and `dev@incus` can hold
  different values without editing the compose file
- auto-detects a matching `<name>.age` when the extension is omitted and
  decrypts it natively in Go; supports post-quantum `age` keys, SSH keys, and
  hardware / FIDO2 keys via `age` plugins (such as `age-plugin-yubikey` and
  `age-plugin-fido2-hmac`); if both plaintext and `.age` exist, octoctl fails
  instead of guessing
- writes decrypted files to the gitignored
  `builds/<target>@<op>/<project>/secrets/`; `octo config show`/`diff` never
  print plaintext
- remote Incus receives files natively over the Incus API; remote
  Podman/Docker connections currently refuse local file mounts with a clear
  error

**Rewriting.** Longest-prefix `registries.rewrite` and `repos.rewrite` rules
for pull-through caches and air-gapped mirrors.

**Upgrades.** `octoctl octo upgrade` steps `@<semver>/r<N>` chart versions
with every step preflight-rendered before any container is touched.

**Operable.** `octoctl octo config validate|show|diff` (with `--json`) for
deterministic, machine-friendly inspection.

## Quick Start

Install the latest release:

```bash
curl -sSfL https://raw.githubusercontent.com/octocompose/octoctl/main/install.sh | sh -s -- -b ~/.local/bin
```

Or grab a prebuilt archive for your platform from the
[releases page](https://github.com/octocompose/octoctl/releases) and put the
binary on your `$PATH`. Building from source needs `go`:

```bash
git clone https://github.com/octocompose/octoctl.git && cd octoctl
just build
```

Then initialize a deployment from a signed chart:

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-app --yes
cd my-app && octoctl up -d
```

Or point it at the `compose.yaml` you already have:

```bash
octoctl up -d                 # render + start via the auto-detected engine
octoctl ps                    # pass-through to the engine
octoctl down                  # stop and remove
octoctl octo config show      # rendered compose.yaml, secrets redacted
```

## Development

Development tools (`go`, `golangci-lint`, `gotestsum`, `just`) are provided by
the workspace `flake.nix`.

```bash
just build          # build dist/octoctl
just run -- up -d   # run from source
just test           # tests with race detector + coverage report
just test-e2e       # remote end-to-end tests, one subtest per available engine;
                    # pick engines with OCTOCTL_TEST_E2E_OPERATORS=incus,podman,docker
                    # (needs a reachable engine, e.g. INCUS_REMOTE for incus)
just test-log       # plain text of the newest test run's log
just lint           # golangci-lint run ./...
just fix <path>     # golangci-lint run --fix <path>
just boundary       # check one-way package import boundaries
just pre-commit     # tidy + boundary + lint + test
```

## Contributing

Fixes and new features are greatly appreciated. Make sure to read our
[contributing guidelines](CONTRIBUTING.md) first!

This project uses LLM tools as development aids.

The `install.sh` script is adapted from
[incus-compose](https://github.com/lxc/incus-compose), whose script is adapted
from [golangci-lint](https://github.com/golangci/golangci-lint).

## License

[Apache License 2.0](LICENSE)
