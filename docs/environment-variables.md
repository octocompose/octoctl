# Environment Variables

## `octoctl` variables

| Variable                              | Equivalent flag             | Description                                                                                                                 |
| ------------------------------------- | --------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `OCTOCOMPOSE_TARGET`                  | `-t`, `--target`            | Target name (`<name>` or `<name>@<operator>`); defaults to `default`                                                        |
| `OCTOCOMPOSE_OPERATOR`                | `-o`, `--operator`          | Compose operator (`incus`, `podman`, `docker`)                                                                              |
| `OCTOCOMPOSE_PROJECT_DIRECTORY`       | `-P`, `--project-directory` | Specify an alternate working directory                                                                                      |
| `OCTOCOMPOSE_CACHE_DIR`               | `--cache-dir`               | Override local Git chart cache directory (default: `<UserCacheDir>/octocompose/repos`)                                      |
| `OCTOCOMPOSE_AGE_KEY`                 | -                           | Raw `AGE-SECRET-KEY-...` identity for decrypting `.age` secrets (highest precedence, useful in CI)                          |
| `OCTOCOMPOSE_AGE_KEY_FILE`            | -                           | Path to an `age` identity file, hardware key stub, or SSH private key                                                       |
| `OCTOCOMPOSE_AGE_RECIPIENTS`          | -                           | Fallback `age` / SSH public key recipients for encrypting secrets during `octo init`                                        |
| `OCTOCOMPOSE_PROGRESS`                | `--progress`                | Progress output; falls back to `INCUS_COMPOSE_PROGRESS`, then `COMPOSE_PROGRESS`                                            |
| `OCTOCOMPOSE_FORGE_TYPE`              | -                           | Forge of an unknown host: `github`, `gitlab`, `gitea`, `forgejo` or `bitbucket` (default: detected)                         |
| `OCTOCOMPOSE_FORGE_API`               | -                           | API base URL of a self-hosted forge; environment tokens are sent to an unknown host only when this is set                   |
| `OCTOCOMPOSE_FORGE_TOKEN`             | -                           | Forge API token, used after `gh auth token` and, on GitHub, `GITHUB_TOKEN` and `GH_TOKEN`                                   |
| `OCTOCOMPOSE_GITHUB_API`              | -                           | Override GitHub API base URL (used by `octo trust add github:<user>`)                                                       |
| `GITHUB_TOKEN`                        | -                           | GitHub API token for authenticated key lookups in `octo trust add github:<user>`, and for the `octo self-update` rate limit |
| `GH_TOKEN`                            | -                           | GitHub API token for forge calls when `GITHUB_TOKEN` is unset                                                               |
| `GITLAB_TOKEN`                        | -                           | GitLab API token when `OCTOCOMPOSE_FORGE_TOKEN` is unset                                                                    |
| `GITEA_TOKEN`, `FORGEJO_TOKEN`        | -                           | Gitea and Forgejo API token when `OCTOCOMPOSE_FORGE_TOKEN` is unset                                                         |
| `BITBUCKET_TOKEN`                     | -                           | Bitbucket API token when `OCTOCOMPOSE_FORGE_TOKEN` is unset                                                                 |
| `OCTOCOMPOSE_SELF_UPDATE_DRAFT`       | `--draft`                   | Consider draft releases in `octo self-update`                                                                               |
| `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | `--pre-release`             | Consider pre-releases in `octo self-update`                                                                                 |

## Engine-native variables

Each built-in operator honors its engine's standard environment variables. When
set, these **take precedence over** the target var files stored under
`octocompose/targets/<name>@<operator>/<var>`.

| Operator | Environment variable(s)                  | Overrides target var file |
| -------- | ---------------------------------------- | ------------------------- |
| `incus`  | `INCUS_REMOTE`                           | `remote`                  |
| `podman` | `CONTAINER_CONNECTION`, `CONTAINER_HOST` | `connection`              |
| `docker` | `DOCKER_CONTEXT`, `DOCKER_HOST`          | `context`                 |
