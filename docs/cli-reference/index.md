# CLI Reference

`octoctl` passes your command to the Compose engine and keeps three things for
itself:

| You type                        | Goes to                                               |
| ------------------------------- | ----------------------------------------------------- |
| Flags below, before the command | `octoctl`                                             |
| `octoctl octo ...`              | `octoctl`, the commands on these pages                |
| `octoctl completion <shell>`    | `octoctl`                                             |
| Anything else                   | `incus-compose`, `podman compose` or `docker compose` |

```bash
octoctl up -d
octoctl -t prod@incus --profile debug up -d   # --profile goes to the engine
octoctl run --rm app -- bash
octoctl up -t 5                               # after the command: the engine's -t
```

## Flags

| Flag                                 | Variable                        | Purpose                                                  |
| ------------------------------------ | ------------------------------- | -------------------------------------------------------- |
| `-t`, `--target <name>[@<operator>]` | `OCTOCOMPOSE_TARGET`            | [Target](../operators-and-targets.md), default `default` |
| `-o`, `--operator <operator>`        | `OCTOCOMPOSE_OPERATOR`          | `incus`, `podman` or `docker`                            |
| `-P`, `--project-directory <dir>`    | `OCTOCOMPOSE_PROJECT_DIRECTORY` | Directory to work in                                     |
| `--progress <mode>`                  | `OCTOCOMPOSE_PROGRESS`          | `auto`, `plain`, `json` or `quiet`                       |

They also work right after `octo`, so an alias behaves like a program of its own:

```bash
alias octo='octoctl octo'
octo -t prod@incus upgrade --dry-run
```

## octo commands

| Command                                                    | Purpose                                     |
| ---------------------------------------------------------- | ------------------------------------------- |
| [`octo init`](init.md)                                     | Create a deployment, add a chart or target  |
| [`octo pull`](pull-verify-and-upgrade.md#octo-pull)        | Fetch newer chart commits                   |
| [`octo verify`](pull-verify-and-upgrade.md#octo-verify)    | Check signatures and charts                 |
| [`octo upgrade`](pull-verify-and-upgrade.md#octo-upgrade)  | Move to newer chart versions                |
| [`octo test`](pull-verify-and-upgrade.md#octo-test)        | Run the tests of the deployment             |
| [`octo backup`](pull-verify-and-upgrade.md#octo-backup)    | Back up volumes, Incus only                 |
| [`octo config`](config-and-trust.md#octo-config)           | Validate, print or compare what is rendered |
| [`octo targets`](config-and-trust.md#octo-targets)         | List targets                                |
| [`octo trust`](config-and-trust.md#octo-trust)             | Manage who may sign deployment changes      |
| [`octo secrets`](../secrets.md)                            | Edit and re-encrypt secrets                 |
| [`octo chart`](chart.md)                                   | Write and publish charts                    |
| [`octo self-update`](config-and-trust.md#octo-self-update) | Replace the binary with the newest release  |

## When octoctl renders

| Engine command                                                              | What happens first                                 |
| --------------------------------------------------------------------------- | -------------------------------------------------- |
| `up`, `build`, `create`, `pull`, `push`, `run`, `watch`, `images`, `config` | Renders                                            |
| All others, such as `down`, `logs`, `exec` and `healthd`                    | Uses the last build, renders only if there is none |
| `<command> --help`                                                          | Nothing                                            |
| `--help`, `--version`                                                       | Prints the `octoctl` text, then that of the engine |

So after you change a value or a secret, run `up`. `restart` does not see it.

Before every one of them, `octoctl` checks the
[signature of the last commit](../charts-and-trust.md#what-is-verified-when) of the
deployment. `octoctl octo verify` checks the whole history.

In a directory without a project, commands that do not render are passed on as they
are, so `ls` works anywhere.

If the check or rendering fails, the engine is not started. The engine runs in
your current directory, so paths such as in `octoctl cp ./dump.sql db:/tmp/` work.

## Shell completion

```bash
# ~/.bashrc
source <(octoctl completion bash)

# ~/.zshrc
source <(octoctl completion zsh)

# fish
octoctl completion fish > ~/.config/fish/completions/octoctl.fish
```

`pwsh` is supported too. Engine commands, flags and service names come from the
engine itself. Service names need a build, so run `up` once.
