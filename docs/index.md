# octoctl

`octoctl` is the CLI for [OctoCompose](https://octocompose.dev/). It wraps
`incus-compose`, `podman compose` or `docker compose`: you keep your
`compose.yaml` and the commands you know, and add signed charts, encrypted
secrets and upgrades that are rendered before they run.

Start from a chart:

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-penpot --yes
cd my-penpot
octoctl up -d
```

Or from the `compose.yaml` you already have:

```bash
octoctl up -d
```

What you edit stays a Compose file:

```yaml
name: my-penpot

x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/penpot
      values:
        public_uri: https://penpot.example.com
```

`octoctl` renders it into one plain `compose.yaml` and hands that to the engine:

```mermaid
flowchart LR
    subgraph IN["Committed"]
        direction TB
        CF["compose.yaml<br/>+ compose.&lt;operator&gt;.yaml"]
        CH["pinned chart<br/>(optional)"]
        SE["*.age secrets"]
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

## Where to go

| You want to                                      | Read                                              |
| ------------------------------------------------ | ------------------------------------------------- |
| Decide whether it fits                           | [Why octoctl](why-octoctl.md)                     |
| Install it and start a stack                     | [Getting Started](getting-started.md)             |
| Look up a command or flag                        | [CLI Reference](cli-reference/index.md)           |
| Change what gets rendered                        | [Configuration](configuration.md)                 |
| Run one deployment on several engines or servers | [Operators and Targets](operators-and-targets.md) |
| Commit secrets safely                            | [Secrets](secrets.md)                             |
| Know what is verified, and when                  | [Charts and Trust](charts-and-trust.md)           |
| Write a chart                                    | [Chart Authoring](chart-authoring.md)             |
| Publish charts and manage their signing keys     | [Chart Maintainers](chart-maintainers.md)         |

## Contributing

Bug reports, fixes and pull requests are welcome at
[github.com/octocompose/octoctl](https://github.com/octocompose/octoctl). Read
[CONTRIBUTING.md](https://github.com/octocompose/octoctl/blob/main/CONTRIBUTING.md)
before opening a pull request.
