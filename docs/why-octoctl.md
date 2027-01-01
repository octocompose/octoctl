# Why octoctl

A `compose.yaml` describes a stack well. It does not say where the file came
from, where its passwords live, or how to get from this version to the next.
`octoctl` adds those parts and leaves running containers to the Compose engine
you already use.

| You have                                   | Use                                      |
| ------------------------------------------ | ---------------------------------------- |
| A `compose.yaml`                           | `octoctl up -d`                          |
| An application somebody published as chart | `octoctl octo init <chart-ref> ./my-app` |
| A newer version of that chart              | `octoctl octo upgrade`                   |

## What it adds

| octoctl brings                      | Which means                                                          |
| ----------------------------------- | -------------------------------------------------------------------- |
| Three engines in one binary         | The same deployment runs on Incus, Podman and Docker                 |
| Targets                             | `staging@incus` and `prod@incus` keep their own secrets and versions |
| Charts written in CUE               | A wrong value fails while rendering, not while starting              |
| Charts from signed Git repositories | No chart registry and no GPG, an SSH key is enough                   |
| `.age` secrets                      | Encrypted files are committed, plaintext is not                      |
| Stepped upgrades                    | Every step is rendered before the first container is touched         |
| Registry and Git rewriting          | Mirrors need a rule in a file, not root on every host                |

Each part works alone. Without a chart you still get secrets, overlays, targets
and rewriting.

## The three engines compared

Charts, secrets, targets and upgrades work with all three. This is where they
differ:

|                                                                       | Incus                                                                                                                               | Podman                                                           | Docker                                                                |
| --------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------- | --------------------------------------------------------------------- |
| Runs through                                                          | `incus-compose`                                                                                                                     | `podman compose`, which runs `docker-compose`                    | `docker compose`                                                      |
| [`octo backup`](cli-reference/pull-verify-and-upgrade.md#octo-backup) | Yes                                                                                                                                 | No                                                               | No                                                                    |
| Volume backup before an upgrade, restored if a step fails             | Yes                                                                                                                                 | No                                                               | No                                                                    |
| One stack across a cluster                                            | Yes, with [`deploy.placement`](https://incus-compose.org/compose/compose-compatibility/services/#cluster-placement-deployplacement) | No                                                               | No, Swarm needs `docker stack`                                        |
| Secrets and configs on a remote engine                                | Yes                                                                                                                                 | Refused                                                          | Refused                                                               |
| OCI images as virtual machines                                        | Planned, see below                                                                                                                  | With an extra runtime such as `krun`                             | With an extra runtime such as Kata Containers                         |
| Also runs                                                             | System containers and VMs                                                                                                           | Pods                                                             |                                                                       |
| Background service                                                    | Yes                                                                                                                                 | Not needed                                                       | Yes                                                                   |
| Root in a container                                                   | Ordinary user on the host by default                                                                                                | Ordinary user when run rootless                                  | Root on the host, unless set up rootless                              |
| Ecosystem                                                             | Small and growing. Tools that need the Docker socket do not work                                                                    | Large. Offers a Docker-compatible API, so many Docker tools work | The largest. Most images, compose files and guides are written for it |

Incus already starts its own machine images as VMs with `incus launch --vm`. The
same for OCI images is
[being worked on](https://github.com/lxc/incus/issues/1360) and not available
yet.

The projects behind them, as of January 2027:

|                             | Incus                                                               | Podman                                                                                                                                        | Docker                                                            |
| --------------------------- | ------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------- |
| Started                     | 2023, as a fork of LXD (2014)                                       | 2017                                                                                                                                          | 2013                                                              |
| Backed by                   | Linux Containers community                                          | Red Hat, CNCF sandbox project                                                                                                                 | Docker, Inc.                                                      |
| Engine license              | Apache-2.0                                                          | Apache-2.0                                                                                                                                    | Apache-2.0                                                        |
| GitHub stars, engine        | [7,000](https://github.com/lxc/incus)                               | [33,600](https://github.com/containers/podman)                                                                                                | [72,600](https://github.com/moby/moby)                            |
| GitHub contributors, engine | 650                                                                 | 1,140                                                                                                                                         | 2,680                                                             |
| Compose tool                | [`incus-compose`](https://github.com/lxc/incus-compose), since 2025 | [`docker-compose`](https://github.com/docker/compose), or [`podman-compose`](https://github.com/containers/podman-compose) if that is missing | [`docker compose`](https://github.com/docker/compose), since 2013 |
| GitHub stars, Compose tool  | 130                                                                 | 39,700, the same tool as Docker                                                                                                               | 39,700                                                            |

In short: Docker has the most users and help, Podman needs no service and no
root, and Incus adds backups, clusters and machines next to your applications.

## Where it fits well

### One deployment, several engines

Put what differs into an overlay next to the base file:

```text
compose.yaml
compose.incus.yaml     # merged only on Incus
compose.podman.yaml    # merged only on Podman
```

```bash
octoctl -o incus up -d
octoctl -o podman up -d
```

### Staging and production in one repository

Each target has its own engine connection, secrets and chart versions:

```bash
octoctl -t staging@incus octo upgrade
octoctl -t staging@incus octo test
octoctl -t prod@incus octo upgrade
```

See [Operators and Targets](operators-and-targets.md).

### Applications somebody else maintains

A chart asks for the few values it needs and keeps the rest as commented
defaults. You own a short file, and a new upstream version is an upgrade rather
than a merge:

```bash
octoctl octo upgrade --dry-run
octoctl octo upgrade
```

### Secrets in the repository

```bash
echo -n 'hunter2' | octoctl octo secrets edit --create db_password
```

This writes `octocompose/secrets/db_password.age` and commits it. Give a
colleague access by adding their public key and re-encrypting. See
[Secrets](secrets.md).

### Deployments with a signed history

`octo init` creates a Git repository whose first commit is signed, and every
`octo` command that changes the deployment adds a signed commit. Who changed a
version or a secret is in `git log`. See
[Charts and Trust](charts-and-trust.md#what-is-verified-when) for what is
checked, and when.

## Where something else fits better

- **You run one stack on one host and keep no secrets in Git.** The engine alone
  is enough.
- **You deploy to Kubernetes.** `octoctl` only drives Compose engines.
- **You need a service that reconciles.** `octoctl` acts when you run it.
  Nothing watches the repository or repairs drift.
- **Your Podman or Docker engine is remote and your stack mounts local files**,
  such as secrets, configs or bind mounts. The engine cannot read files on your
  machine, so `octoctl` refuses. Run `octoctl` on that host, or use Incus, which
  takes secrets and configs over its API. Bind mounts need
  `--allow-remote-mounts` and the files on the Incus server.

## Know before you start

- No release is published yet.
  [Build it from source](getting-started.md#install).
- The Compose engine is not included. `octoctl` needs `incus-compose`, `podman`
  or `docker` installed.
- A chart deployment needs Git SSH signing, because its first commit is signed.
  A plain `compose.yaml` does not.
- Automatic backups before an upgrade work on Incus only.
- An upgrade ends with a `down` and an `up`, so plan for a short outage.
- Signatures tell you who published a chart, not that it is harmless. Review
  what you run.

## See Also

- [Getting Started](getting-started.md) - install and run your first stack
- [CLI Reference](cli-reference/index.md) - what `octoctl` handles and what goes
  to the engine
- [Charts and Trust](charts-and-trust.md) - references, pins and signatures
