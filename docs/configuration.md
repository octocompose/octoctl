# Configuration

All OctoCompose settings live under `x-octocompose:` in your Compose file. The
Compose Specification allows `x-` keys, so editors and other tools keep accepting
the file.

## Files

`octoctl` uses the first of these in the deployment directory:

1. `compose.yaml`
2. `compose.yml`
3. `docker-compose.yaml`
4. `docker-compose.yml`
5. `compose.cue`

### Overlays per operator

`<stem>.<operator>.<ext>` is merged on top when that operator is selected, for
example `compose.incus.yaml` or `docker-compose.podman.yaml`.

Maps merge. **Scalars and lists replace**, so an overlay that sets `ports:` has
to list all of them.

### Includes

```yaml
name: my-cloud

include:
  - ./monitoring.yaml
  - path: ./local-overrides.yaml
```

- Included files come first, then `compose.yaml`, then the operator overlay. The
  later one wins.
- Nested paths are relative to the file that includes them.
- Files outside the deployment directory and cycles are refused, and so are the
  `env_file` and `project_directory` keys.

### compose.cue

Use CUE when values differ per target. The target name and the operator are set
as build tags:

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-penpot --format cue
```

All `.cue` files in the directory are loaded together. One that starts with
`@if(prod)` is only loaded for the `prod` target, one with `@if(incus)` only on
Incus.

## The x-octocompose block

```yaml
x-octocompose:
  charts:
    - chart: github.com/octocompose/charts/apps/penpot
      extensions: []
      values:
        public_uri: https://penpot.example.com
  octoctl:
    operator: incus
    backup: auto
    registries:
      rewrite:
        docker.io: harbor.example.com/dockerhub-proxy
    repos:
      rewrite:
        github.com/octocompose/charts: git.internal/mirrors/octocompose-charts.git
    age:
      recipients: [age1pq1...]
      identities: [~/.config/octocompose/identities/default.key]
```

### charts

Leave it out to run a plain Compose file.

| Field        | Purpose                                                             |
| ------------ | ------------------------------------------------------------------- |
| `chart`      | [Git reference](charts-and-trust.md#chart-references) or local path |
| `extensions` | Optional parts of the chart to enable                               |
| `values`     | Your settings, checked against the schema of the chart              |

Write the reference without a version. The version is pinned per target under
`octocompose/targets/`, where `octo upgrade` moves it. A version in the reference
wins over that pin, for every target.

With several charts, each gets its own `values`. Two charts that define the same
service, network, volume or secret are an error. Give them different
`values.prefix` settings to run them side by side.

### octoctl

| Field                | Purpose                                                      |
| -------------------- | ------------------------------------------------------------ |
| `operator`           | Operator to use when no target decides it                    |
| `backup`             | `auto` (default) or `off`: back up volumes before an upgrade |
| `registries.rewrite` | [Image mirrors](#image-mirrors)                              |
| `repos.rewrite`      | [Git mirrors](#git-mirrors)                                  |
| `age.recipients`     | Additional public keys to encrypt for                        |
| `age.identities`     | Private key files to decrypt with                            |
| `features`           | [Features](features.md) per operator and context             |

### lifecycle and skip

Run your own steps around an upgrade, or drop steps of a chart. See
[Lifecycle steps in a deployment](chart-authoring.md#steps-in-a-deployment).

## Global configuration

`~/.config/octocompose/config.yaml` holds defaults for all your deployments, under
`octoctl:`. The deployment wins over it:

```yaml
octoctl:
  operator: podman
  registries:
    rewrite:
      docker.io: harbor.example.com/dockerhub-proxy
```

An unknown key in this file is an error, and every command that reads it stops.

## Image mirrors

`registries.rewrite` replaces the start of an image name, for images from charts
and from your own files. No engine configuration has to change:

```yaml
registries:
  rewrite:
    # the whole registry
    docker.io: harbor.example.com/dockerhub-proxy
    # one image
    docker.io/library/postgres: ghcr.io/myorg/postgres
```

| Image in the file          | Looked up as                         | Becomes                                                       |
| -------------------------- | ------------------------------------ | ------------------------------------------------------------- |
| `redis:8`                  | `docker.io/library/redis:8`          | `harbor.example.com/dockerhub-proxy/library/redis:8`          |
| `penpotapp/backend:2.20.1` | `docker.io/penpotapp/backend:2.20.1` | `harbor.example.com/dockerhub-proxy/penpotapp/backend:2.20.1` |
| `postgres:15`              | `docker.io/library/postgres:15`      | `ghcr.io/myorg/postgres:15`                                   |

- The longest matching rule wins.
- Images from `localhost`, `127.0.0.1` and `[::1]` are never rewritten.
- To exempt one service, set `x-octocompose.registry-rewrite: false` on it.
- `octoctl` does not check what the mirror serves. Only an image pinned by digest
  is sure to be the same.

`octoctl octo config show` prints the rewritten names.

## Git mirrors

`repos.rewrite` fetches chart repositories from somewhere else:

```yaml
repos:
  rewrite:
    github.com/octocompose/charts: git.internal/mirrors/octocompose-charts.git
```

The commits are the same, so their signatures are verified as usual.

## Rendered output

```text
builds/
  default@incus/
    my-penpot/
      compose.yaml
      compose.<feature>.yaml   # one per active feature
      secrets/                 # decrypted, mode 0600
```

- Relative paths in `volumes`, `env_file`, `build.context` and `configs.*.file`
  become absolute, based on the deployment directory.
- Engine extensions such as `x-incus` are kept.
- `builds/` holds plaintext secrets and is gitignored. Never commit it.

## See Also

- [Operators and Targets](operators-and-targets.md) - how the operator is chosen
- [Environment Variables](environment-variables.md) - the same settings from the
  environment
