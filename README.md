# octoctl

`octoctl` is the CLI for [OctoCompose](https://octocompose.dev/). It wraps
`incus-compose`, `podman compose` or `docker compose`: you keep your `compose.yaml`
and the commands you know, and add signed charts, encrypted secrets and upgrades
that are rendered before they run.

```bash
# start from a signed chart
octoctl octo init octocompose.dev/v1/apps/penpot ./my-penpot --yes
cd my-penpot && octoctl up -d

# or from the compose.yaml you already have
octoctl up -d
```

| octoctl brings                      | Which means                                                          |
| ----------------------------------- | -------------------------------------------------------------------- |
| Three engines in one binary         | The same deployment runs on Incus, Podman and Docker                 |
| Targets                             | `staging@incus` and `prod@incus` keep their own secrets and versions |
| Charts from signed Git repositories | No chart registry and no GPG, an SSH key is enough                   |
| `.age` secrets                      | Encrypted files are committed, plaintext is not                      |
| Stepped upgrades                    | Every step is rendered before the first container is touched         |
| Registry and Git rewriting          | Mirrors need a rule in a file, not root on every host                |

Management commands live under `octoctl octo`. Everything else goes to the engine,
apart from `octoctl completion` and the flags `-t`, `-o`, `-P` and `--progress`
before the command.

## Install

No release is published yet. Building needs `go` and `just`:

```bash
git clone https://github.com/octocompose/octoctl.git && cd octoctl
just build
install -m 0755 dist/octoctl ~/.local/bin/octoctl
```

## Documentation

The documentation is at
[octocompose.dev/octoctl](https://octocompose.dev/octoctl/):

- [Why octoctl](https://octocompose.dev/octoctl/why-octoctl/) - where it fits, and
  where it does not
- [Getting Started](https://octocompose.dev/octoctl/getting-started/)
- [CLI Reference](https://octocompose.dev/octoctl/cli-reference/)
- [Charts and Trust](https://octocompose.dev/octoctl/charts-and-trust/) - what is
  verified, and when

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
