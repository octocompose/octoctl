# Operators and Targets

The **engine** is the software that runs your containers: Incus, Podman or Docker.
The **operator** is the part of `octoctl` that drives it, and the name you choose it
by: `incus`, `podman` or `docker`. A **target** is one place the deployment runs,
written `<name>@<operator>`: `default@docker`, `prod@incus`.

| Operator | Runs             | Connection file | Environment, wins over the file          | Secrets and configs on a remote engine |
| -------- | ---------------- | --------------- | ---------------------------------------- | -------------------------------------- |
| `incus`  | `incus-compose`  | `remote`        | `INCUS_REMOTE`                           | Yes                                    |
| `podman` | `podman compose` | `connection`    | `CONTAINER_CONNECTION`, `CONTAINER_HOST` | Refused                                |
| `docker` | `docker compose` | `context`       | `DOCKER_CONTEXT`, `DOCKER_HOST`          | Refused                                |

Remote Podman and Docker also refuse bind mounts of local files. A remote Incus
needs `--allow-remote-mounts` for them and uses the files of the server. All
three operators are part of the `octoctl` binary. For what else differs, see
[The three engines compared](why-octoctl.md#the-three-engines-compared).

## What a target holds

```text
octocompose/targets/
  staging@incus/
    remote                # staging-host
    versions/github.com/octocompose/charts/apps/penpot    # v2.20.1/r1
  prod@incus/
    remote                # prod-host
    secrets/              # values only prod uses
    recipients/           # keys only prod secrets are encrypted for
    versions/github.com/octocompose/charts/apps/penpot    # v2.19.5/r1
```

`octo` commands commit the files they write here. Plaintext secrets are never
committed, and your own edits are yours to commit. If a host name
should stay out of the repository, leave the connection file away and set the
environment variable.

## Add a target

```bash
octoctl -o podman octo init                     # default@podman
octoctl -P ./stack -t staging@docker octo init  # in another directory
octoctl octo targets                            # list them
```

Without a chart reference, `octo init` adds a target to the existing deployment.
It copies the chart versions from a target of the same name, or from any other
one. `compose.yaml`, secrets and other targets stay as they are.

With two targets of one name, name the operator as well:

```text
$ octoctl up -d
error: multiple targets match for "default": default@docker, default@podman

$ octoctl -o podman up -d
```

## How the target is chosen

The name is `default` unless you pass `-t`. For the operator, the first match
wins:

1. `-t <name>@<operator>`, `-o <operator>` or `OCTOCOMPOSE_OPERATOR`. Values
   that contradict each other are an error.
2. The only `octocompose/targets/<name>@*` directory. Several are an error, and
   so is a missing `default` while other targets exist.
3. `operator` in the Compose file, then in the global configuration.
4. The engine where a project of this name already exists. Several are an error.
5. The first engine that answers, in the order `incus`, `podman`, `docker`.

## See Also

- [`octo init`](cli-reference/init.md) - all flags
- [Secrets](secrets.md#one-value-per-target) - different values per target
