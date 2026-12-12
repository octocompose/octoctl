---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Command routing, leading global flags, Compose action classes, and the octoctl octo management namespace.
editor: markdown
published: true
tags: []
title: CLI Reference
leafwiki_id: octoCli00
leafwiki_title: CLI Reference
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# CLI Reference

`octoctl` is designed as a zero-collision drop-in wrapper around your Compose
engine.

## Command routing

Three things are intercepted by `octoctl` itself:

1. **Leading global flags** - `-t`/`--target` and `-o`/`--operator` must appear
   _before_ the subcommand. `octoctl` consumes them and does **not** forward
   them to the engine.
2. **`octoctl octo ...`** - the `octo` namespace holds all OctoCompose
   management commands and never reaches the Compose engine.
3. **`octoctl completion <shell>`** - emits a shell completion script (see
   below), shadowing the engine's own `completion` subcommand at this position:
   an engine script completes engine commands only, not octoctl's leading flags
   or the `octo` namespace.

Everything else - including top-level `--help`/`--version`, engine-global flags
(`--profile`, `--ansi`), `--` separators, and any flag after the subcommand - is
forwarded verbatim to the selected engine:

```bash
octoctl up -d
octoctl --target prod@incus --profile debug up -d
octoctl --target prod@incus run --rm -- bash
octoctl up --target x          # --target is after "up", so it reaches the engine
```

## Shell Completion

`octoctl completion <shell>` prints a script for `bash`, `zsh`, `fish` or
`pwsh`. It completes the first positional (the Compose subcommands `octoctl`
classifies, then `octo`), the `octo` management commands, and the values of
`-t`/`--target` (`octocompose/targets/` entries) and `-o`/`--operator` (incus,
nerdctl, podman, docker), and needs no Compose engine:

```bash
# .bashrc and .zshrc
source <(octoctl completion bash)
source <(octoctl completion zsh)

# fish
octoctl completion fish > ~/.config/fish/completions/octoctl.fish
```

Nothing is offered past the first engine positional - service names and engine
flags are the engine's to complete - and the `-t=prod` form does not complete,
only the space-separated form does. `-P` is left to the shell's own filename
completion; the emitted fish script restores it for a `--project-directory`
value (its `-f` registration would otherwise suppress it).

## Leading global flags

| Flag                              | Env var                         | Description                                               |
| --------------------------------- | ------------------------------- | --------------------------------------------------------- |
| `-t`, `--target <name>[@<op>]`    | `OCTOCOMPOSE_TARGET`            | Target name (default `default`) and optional operator     |
| `-o`, `--operator <op>`           | `OCTOCOMPOSE_OPERATOR`          | Compose operator (`incus`, `nerdctl`, `podman`, `docker`) |
| `-P`, `--project-directory <dir>` | `OCTOCOMPOSE_PROJECT_DIRECTORY` | Specify an alternate working directory                    |

For `octoctl octo ...` subcommands that accept `--target`/`--operator`, you may
pass them either before `octo` or after the subcommand (passing both with
conflicting values returns an error).

## Compose action classes

When forwarding a Compose command, the selected operator classifies the
subcommand to decide whether to render `builds/<target>/<project>/compose.yaml`
and pass `-f`:

| Class     | Render behavior                               | Commands                                                                                                                                                                  | Passes `-f`? |
| --------- | --------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------ |
| `deploy`  | Always renders fresh                          | `up`                                                                                                                                                                      | Yes          |
| `render`  | Always renders fresh                          | `build`, `create`, `pull`, `push`, `run`, `watch`, `images`, `config`                                                                                                     | Yes          |
| `runtime` | Reuses existing build, or renders if missing  | `down`, `stop`, `start`, `restart`, `kill`, `rm`, `pause`, `unpause`, `ps`, `logs`, `exec`, `top`, `port`, `cp`, `events`, `wait`, `attach`, `stats`, unknown subcommands | Yes          |
| `direct`  | None (works outside any project dir)          | `ls`, `<subcmd> --help` / `-h`                                                                                                                                            | No           |
| `help`    | Prints `octoctl` help, then engine help       | top-level `--help`, `-h`, `help`, bare `octoctl`                                                                                                                          | No           |
| `version` | Prints `octoctl` version, then engine version | top-level `--version`, `-v`, `version`                                                                                                                                    | No           |

If rendering fails, `octoctl` aborts before invoking the Compose engine.
Operators run the engine CLI from your current working directory so relative CLI
paths (such as `octoctl cp ./backup.sql db:/tmp/`) keep working.

## `octoctl octo` commands

| Page                                                               | Commands                                                                                                    |
| ------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------- |
| [init and push](/cli-reference/init-and-push)                      | `octo init`, `octo chart init\|version\|push\|merge`                                                        |
| [pull, verify and upgrade](/cli-reference/pull-verify-and-upgrade) | `octo pull`, `octo verify`, `octo upgrade`                                                                  |
| [config, trust and self-update](/cli-reference/config-and-trust)   | `octo config validate\|show\|diff`, `octo trust add\|remove\|list`, `octo chart revoke`, `octo self-update` |
