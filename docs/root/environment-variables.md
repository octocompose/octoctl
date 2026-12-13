---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Complete reference of octoctl and Compose engine environment variables.
editor: markdown
published: true
tags: []
title: Environment Variables
leafwiki_id: octoEnv01
leafwiki_title: Environment Variables
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Environment Variables

## `octoctl` variables

| Variable                              | Equivalent flag             | Description                                                                                                                 |
| ------------------------------------- | --------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `OCTOCOMPOSE_TARGET`                  | `-t`, `--target`            | Target name (`<name>` or `<name>@<operator>`); defaults to `default`                                                        |
| `OCTOCOMPOSE_OPERATOR`                | `-o`, `--operator`          | Compose operator (`incus`, `nerdctl`, `podman`, `docker`)                                                                   |
| `OCTOCOMPOSE_PROJECT_DIRECTORY`       | `-P`, `--project-directory` | Specify an alternate working directory                                                                                      |
| `OCTOCOMPOSE_CACHE_DIR`               | `--cache-dir`               | Override local Git chart cache directory (default: `<UserCacheDir>/octocompose/repos`)                                      |
| `OCTOCOMPOSE_AGE_KEY`                 | -                           | Raw `AGE-SECRET-KEY-...` identity for decrypting `.age` secrets (highest precedence, useful in CI)                          |
| `OCTOCOMPOSE_AGE_KEY_FILE`            | -                           | Path to an `age` identity file, hardware key stub, or SSH private key                                                       |
| `OCTOCOMPOSE_AGE_RECIPIENTS`          | -                           | Fallback `age` / SSH public key recipients for encrypting secrets during `octo init`                                        |
| `OCTOCOMPOSE_GITHUB_API`              | -                           | Override GitHub API base URL (used by `octo trust add github:<user>`)                                                       |
| `GITHUB_TOKEN`                        | -                           | GitHub API token for authenticated key lookups in `octo trust add github:<user>`, and for the `octo self-update` rate limit |
| `OCTOCOMPOSE_SELF_UPDATE_DRAFT`       | `--draft`                   | Consider draft releases in `octo self-update`                                                                               |
| `OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE` | `--pre-release`             | Consider pre-releases in `octo self-update`                                                                                 |

## Engine-native variables

Each built-in operator honors its engine's standard environment variables. When
set, these **take precedence over** the target var files stored under
`octocompose/targets/<name>@<operator>/<var>`.

| Operator  | Environment variable(s)                     | Overrides target var file |
| --------- | ------------------------------------------- | ------------------------- |
| `incus`   | `INCUS_REMOTE`                              | `remote`                  |
| `nerdctl` | `NERDCTL_NAMESPACE`, `CONTAINERD_NAMESPACE` | `namespace`               |
| `podman`  | `CONTAINER_CONNECTION`, `CONTAINER_HOST`    | `connection`              |
| `docker`  | `DOCKER_CONTEXT`, `DOCKER_HOST`             | `context`                 |
