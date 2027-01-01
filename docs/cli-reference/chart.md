# octo chart

Commands for chart repositories. For the workflow see
[Chart Maintainers](../chart-maintainers.md).

## octo chart init

```bash
octoctl octo chart init --repo ./charts --module github.com/myorg/charts
octoctl octo chart init --vendor .
octoctl octo chart init apps/myapp/v1.0.0/r1
```

| Flag              | Purpose                                                                                                  |
| ----------------- | -------------------------------------------------------------------------------------------------------- |
| `--repo`          | Create a repository for several charts                                                                   |
| `--vendor`        | Create `octo/` inside an application repository                                                          |
| `--module <path>` | CUE module path. Default `github.com/octocompose/charts`, with `--vendor` taken from the `origin` remote |
| `-f`, `--force`   | Delete an existing directory first                                                                       |
| `--dry-run`       | Write nothing                                                                                            |

## octo chart copy

```bash
octoctl octo chart copy <from-dir> [new-version]
```

Copies a version and updates `appVersion`, image tags of the old version and the
references to the chart in `examples/`. `new-version` is `r2` or
`v2.20.1/r1`.

Without it, the command lists open pull requests for the app, local changes and the
newest tag of its first image, and suggests a version.

`--force` deletes an existing destination first, `--dry-run` writes nothing.

## octo chart package

```bash
octoctl octo chart package packages/library/mariadb [--json]
```

Prints tags, versions and channels of a package.

## octo chart push

```bash
octoctl octo chart push [options] <dir>
```

Publishes one version as a pull request:

1. Validates the chart, its extensions and examples.
2. Refuses a version that the target branch already has.
3. Checks that your signing key is active in `signing/`.
4. Commits only this directory on top of the target branch, signed, and pushes it to
   the branch `octo/<dir>`.
5. Opens the pull request. Pushing again updates it, unless somebody else changed the
   branch since. Then it is refused until you run `git fetch`.

Your branch and working tree are not touched. On a terminal you are asked whether to
delete the local directory afterwards.

| Flag              | Default                        | Purpose                              |
| ----------------- | ------------------------------ | ------------------------------------ |
| `--dry-run`       |                                | Only steps 1 to 3, also useful in CI |
| `--remote <name>` | `origin`                       | Remote to push to                    |
| `--base <branch>` | Default branch of the remote   | Branch the pull request goes to      |
| `--title <text>`  | `chore(charts): publish <dir>` | Title                                |
| `--body <text>`   | Summary of the checks          | Description                          |
| `--draft`         |                                | Open as draft                        |

GitHub, GitLab, Gitea, Forgejo and Bitbucket Cloud are supported, see
[tokens](../environment-variables.md#git-forges). Elsewhere the branch is pushed and
you open the pull request yourself.

### Push several changes

A directory that is not a version, such as `.`, publishes everything that changed
below it:

| Changed files                     | Branch                            |
| --------------------------------- | --------------------------------- |
| Everything outside `apps/<name>/` | `octo/<random>`, one for all      |
| `apps/<name>/`                    | `octo/apps/<name>/<version>/r<N>` |

The whole repository is validated once before the first push. `--dry-run` prints the
plan. `--title` and `--body` do not apply, and `octo/` repositories are not
supported.

## octo chart merge

```bash
octoctl octo chart merge 42
octoctl octo chart merge https://github.com/octocompose/charts/pull/42
octoctl octo chart merge --repo github.com/octocompose/charts 42
```

Fetches the pull request into a temporary directory, validates it, signs the result
with your key and pushes it.

- Published versions must be unchanged.
- If `packages/` changed, every chart is validated again.
- If `signing/` changed, the affected keys are shown before you confirm.

| Flag                       | Default                  | Purpose                                                                  |
| -------------------------- | ------------------------ | ------------------------------------------------------------------------ |
| `--strategy <name>`        | `squash`                 | `squash`, `merge` or `ff`. `ff` needs every commit signed by a known key |
| `-m`, `--message <text>`   | Title and number         | Commit message, not for `ff`                                             |
| `--base <branch>`          | Base of the pull request | Branch to merge into                                                     |
| `--repo <host/owner/repo>` | Current directory        | Work without a checkout                                                  |
| `--remote <name>`          | `origin`                 | Remote of the checkout                                                   |
| `--dry-run`                |                          | Do everything except pushing                                             |
| `-y`, `--yes`              |                          | Do not ask                                                               |

GitHub does not recognize a squash merge made this way, so `octoctl` closes the pull
request with a comment. If that fails, you get a warning, and the merge stays.

## octo chart revoke

```bash
octoctl octo chart revoke [options] <key>
```

`<key>` is `SHA256:<fingerprint>` or `<role>/<uuid>[/<version>]`. Revokes the key in
every role it has.

| Flag              | Default           | Purpose                                                                         |
| ----------------- | ----------------- | ------------------------------------------------------------------------------- |
| `--until <time>`  | Now               | Last moment the key is valid, such as `2026-12-08T02:00:00Z`. Not in the future |
| `--reason <text>` |                   | One line, stored with the key                                                   |
| `--dir <path>`    | Current directory | Chart repository                                                                |
| `--dry-run`       |                   | Show which commits and releases are affected                                    |
| `--no-commit`     |                   | Write the files without committing                                              |

See [Revoke a key](../chart-maintainers.md#revoke-a-key).
