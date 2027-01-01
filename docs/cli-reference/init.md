# octo init

```bash
octoctl octo init <chart-ref> [dir]   # create a deployment
octoctl octo init <chart-ref> .       # in a deployment: add a chart
octoctl octo init                     # in a deployment: add a target
```

| Flag                                 | Purpose                                                              |
| ------------------------------------ | -------------------------------------------------------------------- |
| `-t`, `--target <name>[@<operator>]` | Target to create, default `default`                                  |
| `-o`, `--operator <operator>`        | Operator for the target                                              |
| `--format yaml\|cue`                 | Write `compose.yaml` or `compose.cue`                                |
| `--values <file>`                    | Take the values from a file instead of asking                        |
| `--ext <name,...>`                   | Chart extensions to enable, `none` for no defaults                   |
| `-y`, `--yes`                        | Trust the signers and skip confirmations                             |
| `-f`, `--force`                      | Delete the destination first. When adding a target, only that target |
| `--dry-run`                          | Write nothing                                                        |
| `--cache-dir <dir>`                  | Where chart repositories are cached                                  |

## Create a deployment

```bash
octoctl octo init octocompose.dev/v1/apps/penpot ./my-penpot
octoctl octo init ./charts/apps/myapp/v1.0.0/r1 ./test
```

The reference can be a [Git reference](../charts-and-trust.md#chart-references) or a
local path. An existing directory is only replaced with `--force`, and only once the
new deployment is complete. `user.name` and `user.email` have to be set in Git.

If your global Git configuration has no `gpg.format = ssh` with a `user.signingkey`,
you are asked for an SSH key. It goes into the local Git configuration of the
deployment, so a global GPG setup stays as it is. Local configuration is not cloned.
In another clone, set the key again:

```bash
git config user.signingkey ~/.ssh/id_ed25519
```

Without a terminal there is no question: a configured SSH key is used, anything else
is an error.

**`--yes` does not silence every prompt.** Values, project name and format are still
asked when there is a terminal. For scripts, give it no input, and every question
takes its default:

```bash
octoctl -o docker octo init octocompose.dev/v1/apps/penpot ./my-penpot \
  --yes --values penpot.yaml < /dev/null
```

The values file holds only the values of the chart:

```yaml
public_uri: https://penpot.example.com
admin_console: true
```

## Add a chart

```bash
cd my-penpot
octoctl -o docker octo init octocompose.dev/v1/apps/vaultwarden .
```

This adds an entry to `x-octocompose.charts` and asks for the values, extensions and
secrets of the chart, like a new deployment. Values of
[features](../features.md) are not asked for. Every target gets the new chart. If its
repository is already pinned, you are not asked to trust it again.

Name the operator of your target with
`-o` or `-t`. Otherwise you are asked, and `--yes` may pick another operator and create
a second target.

With `compose.cue`, add the chart to the file yourself and run `octo pull`.

## Add a target

```bash
octoctl -o podman octo init
octoctl octo init -t staging@docker
```

See [Operators and Targets](../operators-and-targets.md#add-a-target).
