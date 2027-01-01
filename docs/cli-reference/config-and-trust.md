# config, trust and self-update

## octo config

```bash
octoctl octo config validate   # check, --json for scripts
octoctl octo config show       # print the rendered compose.yaml
octoctl octo config diff       # compare with the last build
```

None of these decrypts secrets or starts the engine. `show` and `diff` print
messages of charts to stderr, so the output can be piped:

```bash
octoctl -t prod@incus octo config show > prod.yaml
```

```json
{
  "valid": true,
  "target": "default@incus",
  "project": "my-penpot"
}
```

## octo targets

```bash
octoctl octo targets
```

Prints the targets of the deployment, one per line.

## octo trust

Manages the keys that may sign changes to the deployment. Each change is a commit,
signed by you as a maintainer. Other changes in the working tree stay uncommitted.

```bash
octoctl octo trust list
octoctl octo trust add github:bob
octoctl octo trust add --role maintainer ./alice.pub
octoctl octo trust add "ssh-ed25519 AAAA... bob"
octoctl octo trust remove --reason "left the team" SHA256:14fWY...
```

| Command  | Flag              | Purpose                                                                    |
| -------- | ----------------- | -------------------------------------------------------------------------- |
| `add`    | `--role <role>`   | `signer` (default) or `maintainer`                                         |
| `remove` | `--until <time>`  | Last moment the key is valid, such as `2026-12-08T02:00:00Z`. Default: now |
| `remove` | `--reason <text>` | One line, stored with the key                                              |

`github:<user>` adds every SSH **signing** key of that account. `remove` revokes the
key and keeps the entry, so `list` shows it as `revoked until <time>`. The last
maintainer cannot be removed, and `--until` cannot be earlier than a commit the key
already signed.

See [Two chains of trust](../charts-and-trust.md#two-chains-of-trust).

## octo self-update

```bash
octoctl octo self-update
```

Replaces the binary with the newest release after comparing its checksum. A release
without checksums is refused. The command exists only if you can write to the
directory of the binary.

| Flag            | Variable                              | Purpose                 |
| --------------- | ------------------------------------- | ----------------------- |
| `--draft`       | `OCTOCOMPOSE_SELF_UPDATE_DRAFT`       | Also use draft releases |
| `--pre-release` | `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | Also use pre-releases   |

The checksum shows that the download is complete, not where it was built. For that:

```bash
gh attestation verify octoctl_1.0.0_linux_amd64.tar.gz --repo octocompose/octoctl
```
