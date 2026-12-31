# Operators and Targets

`octoctl` compiles three Compose operators directly into the binary - no
external operator plugins or downloads required.

## Built-in operators

Fresh stacks rank available engines in reverse-popularity order: **`incus` ->
`podman` -> `docker`**.

| Operator | Engine CLI       | Target var file | Env var override (wins over file)        | Remote file handling                        |
| -------- | ---------------- | --------------- | ---------------------------------------- | ------------------------------------------- |
| `incus`  | `incus-compose`  | `remote`        | `INCUS_REMOTE`                           | Native over the Incus API                   |
| `podman` | `podman compose` | `connection`    | `CONTAINER_CONNECTION`, `CONTAINER_HOST` | Fails clearly if remote + local build files |
| `docker` | `docker compose` | `context`       | `DOCKER_CONTEXT`, `DOCKER_HOST`          | Fails clearly if remote + local build files |

## Multi-target directory layout

Every deployment target is keyed by `<name>@<operator>` under
`octocompose/targets/`:

```text
octocompose/
  targets/
    default@incus/
      remote              # single trimmed line (e.g. "prod-host")
      secrets/            # optional per-target *.age overrides
      recipients/         # optional per-target age/SSH .pub keys
      versions/
        github.com/octocompose/charts/
          apps/penpot     # v2.19.5/r1 (one version file per chart in the deployment)
          apps/immich     # v3.4.2/r1
    staging@incus/
      remote              # staging-host
      versions/...
    default@podman/
      ...
```

Keying by `<name>@<operator>` lets you switch engines on the same target name
(`default@incus` vs `default@podman`) or maintain `staging@incus` and
`prod@incus` side by side without colliding state, secrets, or chart versions.

## Adding a target to an existing deployment

```bash
octoctl -o podman octo init                     # default@podman next to default@incus
octoctl -P ./stack -t staging@docker octo init  # a staging target on Docker, run from elsewhere
```

`octoctl octo init` with no `<chart-ref>` adds one
`octocompose/targets/<name>@<operator>/` directory to an existing deployment,
copying the pinned chart versions from the name's other targets (or, failing
that, from any target). Nothing else is touched.

## Listing targets

```bash
octoctl octo targets                    # from the deployment root
octoctl octo -P ./stack targets         # or point -P at the deployment
```

Prints every `octocompose/targets/<name>@<operator>/` directory, sorted, one
per line - the same names `-t`/`--target` completion offers. Directories
without a `<name>@<operator>` shape are skipped, and a deployment without
targets prints nothing. Outside a deployment repository the command errors
like the other deployment commands.

Once a second `<name>@*` directory exists, a plain `octoctl up` for that name is
ambiguous and fails; select the target with `-o <op>`, `-t <name>@<op>`, or
`OCTOCOMPOSE_OPERATOR`. `octo init` prints one of two notes accordingly:

```text
note: multiple <name>@* targets; select one with -o <op>, -t <name>@<op>, or OCTOCOMPOSE_OPERATOR
note: first <name>@* target; plain octoctl up now selects it
```

Target var precedence:

1. Engine-native environment variable (e.g. `INCUS_REMOTE`, `DOCKER_CONTEXT`)
2. File `octocompose/targets/<name>@<operator>/<var>`
3. Engine's own default

## 5-step operator and target resolution

When you run `octoctl` (for target `<name>`, defaulting to `default`):

1. **Explicit:** `-t/--target <name>@<op>`, `-o/--operator <op>`, or
   `OCTOCOMPOSE_OPERATOR`. Conflicting values between `--target` and
   `--operator` fail loudly.
2. **Single target directory match:** If exactly one
   `octocompose/targets/<name>@*` directory exists, its `<operator>` is selected
   automatically without probing. If no `targets/default@*` exists while other
   targets (`staging@incus`, `prod@incus`) do, `octoctl` errors rather than
   guessing (except for projectless commands like `--help`, `--version`, or
   `ls`, which pick the first available target).
3. **Configured:** `x-octocompose.octoctl.operator` in your Compose file, then
   `operator` in `~/.config/octocompose/config.yaml`.
4. **"Where it lives" probe:** Queries all available engines in parallel for an
   existing project matching the Compose project name. Exactly 1 match selects
   that engine; more than 1 match fails loudly listing candidates.
5. **Fresh stack fallback:** Picks the first installed and reachable engine in
   ranking order: `incus` -> `podman` -> `docker`.

## Git policy for `octocompose/`

Deployments are git repositories from day 0. `octo init` gitignores `builds/`
and plaintext secrets (`octocompose/secrets/*` and
`octocompose/targets/*/secrets/*`, with `*.age` re-included) and commits
everything else - `sources/` pins, `recipients/`, `targets/*/versions/`, and
encrypted `targets/*/secrets/*.age` - as signed commits on the deployment
chain. Later commands commit only the files they wrote: your own edits to
`compose.yaml` or `recipients/` stay uncommitted until you commit them. Review
host-specific target vars like `remote` before sharing a
deployment repo, and never place plaintext secrets under `secrets/` directories.
Per-host overrides always work via engine environment variables.
