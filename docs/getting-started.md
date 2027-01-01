# Getting Started

## Prerequisites

One Compose engine, installed and reachable:

- `incus-compose`
- `podman compose`, with `docker-compose` (preferred by Podman) or
  `podman-compose` installed
- `docker compose`

For a chart deployment you also need an SSH key and a Git identity:

```bash
git config --global user.name "Jane Doe"
git config --global user.email jane@example.com
```

`octoctl` has Git built in and reads this configuration itself. It only runs `git` to
update your checkout after `octo chart merge`, and `ssh-keygen` to sign with security
keys and keys that have a passphrase.

Commits in a deployment are signed with SSH. If your Git does not sign with SSH yet,
`octo init` asks for the key and sets it for that deployment only. See
[Why do I need an SSH key?](faq.md#why-do-i-need-an-ssh-key)

## Install

No release is published yet, so build from source. This needs `go` and `just`:

```bash
git clone https://github.com/octocompose/octoctl.git
cd octoctl
just build
install -m 0755 dist/octoctl ~/.local/bin/octoctl
```

Once there are releases, the installer downloads one, checks its checksum and
puts the binary into the directory given with `-b`:

```bash
curl -sSfL https://raw.githubusercontent.com/octocompose/octoctl/main/install.sh | sh -s -- -b ~/.local/bin
```

`octoctl octo self-update` then replaces the binary in place.

Check the result. This prints the `octoctl` version, then the version of the
engine it found:

```bash
octoctl --version
```

[Shell completion](cli-reference/index.md#shell-completion) is optional.

## Start from a chart

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-penpot
```

`octo init` then:

1. Downloads the chart repository and verifies its signatures.
2. Shows who signed it and asks whether you trust that. The answer is pinned.
3. Asks for the config format, project name and operator (`incus`, `podman`
   or `docker`).
4. Asks for the values the chart needs. Everything else ends up as commented
   defaults in your `compose.yaml`.
5. Generates or asks for secrets and encrypts them.
6. Creates a Git repository and commits all of it, signed.

Add `--yes` to skip the confirmations, or `--values <file>` to answer the value
prompts from a file. If you have no `age` key yet, `octo init` offers to create
one. **Back up `~/.config/octocompose/identities/`**: without it the secrets
cannot be decrypted.

Then check and start the stack:

```bash
cd my-penpot
octoctl octo config validate
octoctl up -d
```

You now have:

```text
my-penpot/
  compose.yaml                  # your values
  .gitignore                    # builds/ and plaintext secrets
  signing/                      # keys allowed to change this deployment
  octocompose/
    sources/                    # which chart repository, at which commit
    targets/default@incus/      # engine settings and chart versions
    recipients/                 # public keys the secrets are encrypted for
    secrets/                    # *.age files
```

Later, move to a newer chart version:

```bash
octoctl octo upgrade --dry-run
octoctl octo upgrade
```

## Start from a compose.yaml

No chart, Git repository or signing key needed:

```yaml
services:
  app:
    image: docker.io/library/alpine:3.20
    command: ["sleep", "infinity"]
```

```bash
octoctl octo config validate   # check against the Compose Specification
octoctl octo config show       # print what the engine will get
octoctl up -d
octoctl logs -f
octoctl down
```

To change something for one engine only, put it into `compose.incus.yaml`,
`compose.podman.yaml` or `compose.docker.yaml` next to the base file.

Commands that write to the deployment, such as `octo secrets edit`, need the
signed repository that `octo init` creates.

## See Also

- [CLI Reference](cli-reference/index.md) - every command and flag
- [Configuration](configuration.md) - overlays, includes, CUE and rewriting
- [Secrets](secrets.md) - add, edit and share secrets
- [Operators and Targets](operators-and-targets.md) - add a second engine or
  server
