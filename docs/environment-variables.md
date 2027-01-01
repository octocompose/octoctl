# Environment Variables

## octoctl

| Variable                              | Flag                        | Purpose                                   |
| ------------------------------------- | --------------------------- | ----------------------------------------- |
| `OCTOCOMPOSE_TARGET`                  | `-t`, `--target`            | Target, `<name>` or `<name>@<operator>`   |
| `OCTOCOMPOSE_OPERATOR`                | `-o`, `--operator`          | `incus`, `podman` or `docker`             |
| `OCTOCOMPOSE_PROJECT_DIRECTORY`       | `-P`, `--project-directory` | Directory to work in                      |
| `OCTOCOMPOSE_PROGRESS`                | `--progress`                | `auto`, `plain`, `json` or `quiet`        |
| `OCTOCOMPOSE_CACHE_DIR`               | `--cache-dir`               | Where chart repositories are cached       |
| `OCTOCOMPOSE_SELF_UPDATE_DRAFT`       | `--draft`                   | Let `octo self-update` use draft releases |
| `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | `--pre-release`             | Let `octo self-update` use pre-releases   |

A flag wins over its variable. `INCUS_COMPOSE_PROGRESS` and `COMPOSE_PROGRESS` are
used when `OCTOCOMPOSE_PROGRESS` is not set.

## Secrets

| Variable                     | Purpose                                             |
| ---------------------------- | --------------------------------------------------- |
| `OCTOCOMPOSE_AGE_KEY`        | Private key itself, for example in CI               |
| `OCTOCOMPOSE_AGE_KEY_FILE`   | Path to a private key                               |
| `OCTOCOMPOSE_AGE_RECIPIENTS` | Additional public keys to encrypt for, one per line |

## Git forges

`octo chart push`, `octo chart merge` and `octo trust add github:<user>` need a
token. `gh auth token` is asked first, then these in order:

| Forge          | Variables                                                 |
| -------------- | --------------------------------------------------------- |
| GitHub         | `GITHUB_TOKEN`, `GH_TOKEN`, `OCTOCOMPOSE_FORGE_TOKEN`     |
| GitLab         | `OCTOCOMPOSE_FORGE_TOKEN`, `GITLAB_TOKEN`                 |
| Gitea, Forgejo | `OCTOCOMPOSE_FORGE_TOKEN`, `GITEA_TOKEN`, `FORGEJO_TOKEN` |
| Bitbucket      | `OCTOCOMPOSE_FORGE_TOKEN`, `BITBUCKET_TOKEN`              |

| Variable                 | Purpose                                                        |
| ------------------------ | -------------------------------------------------------------- |
| `OCTOCOMPOSE_FORGE_TYPE` | Forge software on a host `octoctl` does not know               |
| `OCTOCOMPOSE_FORGE_API`  | API address of such a host. Without it, no token is sent there |
| `OCTOCOMPOSE_GITHUB_API` | GitHub API address for `octo trust add github:<user>`          |

`octo self-update` uses `GITHUB_TOKEN` to raise the request limit.

## Engines

These win over the connection file of the target:

| Operator | Variables                                | File         |
| -------- | ---------------------------------------- | ------------ |
| `incus`  | `INCUS_REMOTE`                           | `remote`     |
| `podman` | `CONTAINER_CONNECTION`, `CONTAINER_HOST` | `connection` |
| `docker` | `DOCKER_CONTEXT`, `DOCKER_HOST`          | `context`    |
