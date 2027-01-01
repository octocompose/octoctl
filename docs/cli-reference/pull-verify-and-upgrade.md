# pull, verify and upgrade

## octo pull

```bash
octoctl octo pull
```

Fetches the pinned chart repositories, verifies all new commits and moves the pins.
Chart versions stay, use [`octo upgrade`](#octo-upgrade) to change them. The next
`up` can still bring newer images, because a
[package tag](../chart-maintainers.md#packages) may have moved. Check with
`octoctl octo config diff`.

| Flag                       | Purpose                                                              |
| -------------------------- | -------------------------------------------------------------------- |
| `--repo <host/owner/repo>` | Only this repository. Outside a deployment: fetch and verify any one |
| `--cache-dir <dir>`        | Where chart repositories are cached                                  |

## octo verify

```bash
octoctl octo verify                                     # the deployment and pinned charts, offline
octoctl octo verify --repo github.com/octocompose/charts # a whole repository
octoctl octo verify --repo ./charts                     # local, with unpushed commits
octoctl octo verify --dir ./charts                      # files only, no signatures
```

| Form                          | Signatures                                            | Charts                              |
| ----------------------------- | ----------------------------------------------------- | ----------------------------------- |
| In a deployment               | Its whole history, and charts up to the pinned commit | Pinned versions exist               |
| `--repo`, not in a deployment | Every branch and tag                                  | All versions and packages are valid |
| `--dir`                       | No                                                    | All versions and packages are valid |

In a deployment, `--repo` checks only that pinned repository. What "every branch
and tag" covers is explained in
[What the walk covers](../charts-and-trust.md#what-the-walk-covers).

Output goes to stderr, and without a terminal there is none. The exit code tells you
the result. For a log in CI, add `--progress plain`.

## octo upgrade

```bash
octoctl octo upgrade --dry-run
octoctl octo upgrade
octoctl octo upgrade --to v2.20.1
octoctl octo upgrade --chart github.com/octocompose/charts/apps/immich --to v4.0.1/r2
```

| Flag                                 | Purpose                                                                                              |
| ------------------------------------ | ---------------------------------------------------------------------------------------------------- |
| `-t`, `--target <name>[@<operator>]` | Target to upgrade                                                                                    |
| `-o`, `--operator <operator>`        | Operator of the target                                                                               |
| `--dry-run`                          | Render every step and print the plan                                                                 |
| `--to <version>`                     | Stop at this version, default the newest stable one. For a single chart                              |
| `--chart <ref>`                      | Only this chart, written as in `compose.yaml`                                                        |
| `--no-backup`                        | Do not back up volumes first                                                                         |
| `--keep-failed`                      | Keep the build of a failed step, **including decrypted secrets**                                     |
| `--force`                            | Also run [manual steps](../chart-authoring.md#run-a-step-only-sometimes), even without a new version |
| `--cache-dir <dir>`                  | Where chart repositories are cached                                                                  |

### Which versions it goes through

Within a major version it goes straight to the newest. Across major versions, it
stops at the last version of each:

```text
available:  v1.0.0  v1.2.0  v1.9.0  v2.0.0  v2.5.0  v3.1.0
plan:       v1.0.0 -> v1.9.0 -> v2.5.0 -> v3.1.0
```

If an application needs a stop in between, go there first with `--to`.

### What happens

1. The deployment and all new chart commits are verified.
2. Every step is rendered. If one fails, nothing has been touched.
3. For each step: run the `pre-upgrade` steps of the chart, back up the volumes
   (once, before the first deploy), and run `up -d --remove-orphans`.
4. The `post-upgrade` steps run once.
5. The stack is recreated with `down` and `up`.
6. The new pins are committed, signed.

Backups need Incus. On Podman and Docker you get a message and the upgrade goes on
without one.

### When it fails

| Fails in                     | Result                                                                                         |
| ---------------------------- | ---------------------------------------------------------------------------------------------- |
| Rendering                    | Nothing changed                                                                                |
| `pre-upgrade`                | The pins are restored, nothing was deployed                                                    |
| Starting a step, `Ctrl-C`    | The pins are restored, then the backup, if there is one, and the old version is deployed again |
| `post-upgrade` or recreating | **The upgrade stays.** The new pins are in the working tree, not committed                     |

Without a backup, only the configuration goes back. Data that a new version already
migrated stays migrated, so take your own backup on Podman and Docker.

## octo test

```bash
octoctl octo test
```

Runs the `test` steps of the deployment against the running stack. Like `up`, it
first checks the [last commit](../charts-and-trust.md#what-is-verified-when).

| Exit code | Meaning                                                                                 |
| --------- | --------------------------------------------------------------------------------------- |
| 0         | All passed, or there are no tests                                                       |
| 1         | At least one failed. The others still ran. Also any other error, such as a failed check |
| 2         | The stack is not running                                                                |

`--json` prints the results for scripts, `--verbose` the output of every step.

## octo backup

```bash
octoctl octo backup create --name before-maintenance
octoctl octo backup list
octoctl octo backup verify
octoctl octo backup restore --name before-maintenance --yes
octoctl octo backup delete --keep-last 5
```

Runs `incus-compose backup` for the target and passes on all flags, see the
[incus-compose documentation](https://incus-compose.org/compose/cli-reference/extensions/backup/).
Podman and Docker have no such command. Like `down`, it first checks the
[last commit](../charts-and-trust.md#what-is-verified-when).

To turn off the backup before upgrades, set `x-octocompose.octoctl.backup: off`.

## See Also

- [What is verified, when](../charts-and-trust.md#what-is-verified-when)
- [Lifecycle steps](../chart-authoring.md#lifecycle-steps)
