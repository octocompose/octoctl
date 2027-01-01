# Chart Authoring

A chart is a directory of [CUE](https://cuelang.org/) files that renders to a
Compose file. This page covers what goes into it. To publish one, see
[Chart Maintainers](chart-maintainers.md).

```text
apps/myapp/v1.0.0/r1/
  chart.cue                       # name, version, description
  config.cue                      # what users can set
  services.cue                    # services, networks, volumes, secrets
  examples/default/values.yaml    # checked before publishing
```

All files use the same package name. The file names are a convention, `octoctl`
loads every `.cue` file in the directory.

```bash
octoctl octo chart init apps/myapp/v1.0.0/r1             # create it
octoctl octo init ./apps/myapp/v1.0.0/r1 /tmp/test       # try it
octoctl octo verify --dir .                              # check it
```

## Metadata

```cue
package myapp

meta: {
	name:        "myapp"
	appVersion:  "1.0.0"
	description: "My application"
	maintainers: ["Jane Doe <jane@example.com>"]
}
```

## Values

```cue
package myapp

values: {
	// Start of every service and network name.
	prefix: *"myapp-" | string

	// Address users open in their browser.
	public_uri: string & =~"^https?://" @init(default="http://localhost:8080")

	port:      *8080 | int & >0 & <=65535 @init(prompt)
	log_level: *"info" | "debug" | "error"

	smtp: {
		enabled: *false | bool   @init(prompt)
		host:    *"mail.example.com" | string @init(prompt, on="values.smtp.enabled")
	}
}
```

What `octo init` does with a field:

| Field                             | octo init                                         |
| --------------------------------- | ------------------------------------------------- |
| Without a default                 | Asks                                              |
| With a default (`*value`)         | Writes it as a comment                            |
| `@init(prompt)`                   | Asks, and suggests the default                    |
| `@init(default="...")`            | Asks, and suggests this. The field stays required |
| `@init(on="values.smtp.enabled")` | Only if that value was answered with `true`       |
| `@deprecated(use port)`           | Prints the text above the question                |

Comments are shown above the question, and the choices of fields such as `log_level`
are listed. Write both for the person who installs your chart.

## Services

```cue
package myapp

import pg "github.com/octocompose/charts/packages/library/postgres:pkg"

secrets: {
	"\(values.prefix)db_password": "x-octocompose": generate: "urlsafe:32"
}

services: {
	"\(values.prefix)postgres": pg.tags."v15" & {
		volumes: ["postgres:/var/lib/postgresql/data"]
		secrets: ["\(values.prefix)db_password"]
		environment: POSTGRES_PASSWORD_FILE: "/run/secrets/\(values.prefix)db_password"
	}
	"\(values.prefix)web": {
		image:   *"docker.io/myorg/myapp:1.0.0" | string
		restart: *"always" | string
		ports: ["\(values.port):8080"]
		environment: PUBLIC_URI: values.public_uri
		depends_on: "\(values.prefix)postgres": condition: "service_healthy"
	}
}

volumes: postgres: {}
```

- **Put `values.prefix` into every name.** Two charts that define the same name
  cannot run in one deployment.
- `pg.tags."v15"` comes from a [package](chart-maintainers.md#packages). Your chart
  has to be in the same repository.
- `generate` and `prompt` are described in
  [Secrets from charts](secrets.md#secrets-from-charts).

### Healthchecks

Write a `healthcheck` with a `test` for every service that others wait for with
`service_healthy`. Do not rely on the one in the image: `podman-compose` ignores it,
and some images have none.

```cue
healthcheck: {
	test: ["CMD-SHELL", "pg_isready"]
	interval:     "5s"
	retries:      5
	start_period: "30s"
}
```

Give a slow service a long `start_period`. One that loads for minutes is otherwise
reported as unhealthy before it is ready.

### One operator only

A file that starts with `@if(<operator>)` is loaded for that operator only:

```cue
@if(incus)

package myapp

services: "\(values.prefix)web": "x-incus": "limits.memory": "1GiB"
```

## Messages

```cue
diagnostics: {
	if values.smtp.enabled == false {
		warnings: ["Without SMTP, users cannot reset their password."]
	}
	deprecations: ["values.port will be removed in v2."]
	info: ["Open \(values.public_uri) to create the first user."]
	refuses: podman: "needs a privileged device"
}
```

| Key            | Effect                                          |
| -------------- | ----------------------------------------------- |
| `errors`       | Rendering fails with these messages             |
| `refuses`      | Rendering fails for that operator               |
| `warnings`     | Printed                                         |
| `deprecations` | Printed                                         |
| `info`         | Printed, on `up` after the engine has succeeded |

A package can mark a tag as outdated for every chart that uses it, with
`"x-octocompose": deprecated: "..."` on the service.

## Lifecycle steps

A step is a container that runs once around an upgrade, such as a migration:

```cue
lifecycle: {
	steps: {
		migrate: {
			service: "\(values.prefix)web"
			command: ["myapp", "migrate"]
		}
		reachable: {
			service: "\(values.prefix)web"
			command: ["wget", "-qO-", "http://\(values.prefix)web:8080/health"]
			networks: ["default"]
		}
	}
	run: {
		"pre-upgrade": ["migrate"]
		test: ["reachable"]
	}
}
```

| Phase                                                                                       | Runs                                       |
| ------------------------------------------------------------------------------------------- | ------------------------------------------ |
| `pre-upgrade`                                                                               | Before each version is deployed            |
| `post-upgrade`                                                                              | Once, after the last version               |
| `test`                                                                                      | With `octo test`                           |
| `pre-install`, `post-install`, `pre-rollback`, `post-rollback`, `pre-delete`, `post-delete` | **Not yet.** They are checked and rendered |

A step uses the image and volumes of a `service`, or names its own `image` and
`volumes`. `command` is required. `entrypoint`, `user`, `working_dir`,
`environment`, `secrets`, `networks` and `depends_on` are optional.

- A step runs every time its phase runs, so it has to be repeatable.
- The first failure stops the phase. In `test`, all steps run.
- `test` steps do not start other services. They look at what is running.
- `up` never runs steps.

To run a failed step again, use the file named in the error:

```text
builds/<target>/octo_phases/pre-upgrade.yaml
```

### Run a step only sometimes

```cue
steps: "pg-upgrade": {
	image:   "ghcr.io/example/postgres-upgrade:latest"
	volumes: ["postgres:/var/lib/postgresql/data"]
	command: ["major-upgrade.sh"]
	when: ["major-upgrade", "manual"]
}
```

| `when`          | Runs if                                          |
| --------------- | ------------------------------------------------ |
| `major-upgrade` | The major version of this chart changes          |
| `minor-upgrade` | The minor version changes and the major does not |
| `manual`        | The user passed `--force` to `octo upgrade`      |

One match is enough. Version conditions only work in `pre-upgrade`, because
`post-upgrade` runs once for all versions.

### Steps in a deployment

Users can add steps, run yours in another phase, and skip them. They are addressed
as `<chart>/<step>`:

```yaml
x-octocompose:
  lifecycle:
    steps:
      report:
        image: docker.io/library/busybox:1.36
        volumes: ["data:/data"]
        command: ["ls", "/data"]
    run:
      post-upgrade: [myapp/migrate, report]
  skip: [myapp/reachable]
```

An address in `skip` that does not exist is an error. Image mirrors and host paths
work in steps as they do in services.

## Extensions

Optional parts of a chart live in `extensions/<name>/` and use the same package
name:

```text
apps/opencloud/v1.0.0/r1/
  services.cue
  extensions/
    collabora/collabora.cue
    web/drawio/drawio.cue      # enabled as web/drawio
```

```cue
meta: extensions: collabora: {
	description: "Collabora Online office suite"
	default:     true
}
```

`octo init` offers them, and users list the ones they want under `extensions:`.

The chart and its extensions are evaluated together, so an extension can add to a
hidden field:

```cue
// services.cue
_volumes: base: "data:/var/lib/opencloud"
services: opencloud: volumes: [for _, v in _volumes {v}]

// extensions/clamav/clamav.cue
_volumes: clamav: "clamav-socket:/var/run/clamav"
```

## Support for special octoctl builds

`octoctl` can be built with additions of its own. A chart can ask for them by name:

```cue
import "list"

octoctl: extensions: *[] | [...string]

if list.Contains(octoctl.extensions, "forge") {
	services: forge: image: "forge:latest"
}
```

Keep the `*[]`, or the chart fails on every other build. To load a whole file only
when the name is there, start it with `@hasExtension("forge")`.

## Examples

Each chart needs at least one example. They are rendered by `octo chart push` and
`octo chart merge`:

```yaml
# examples/default/values.yaml
public_uri: https://myapp.example.com
```

Users can start from it:

```bash
octoctl octo init ./apps/myapp/v1.0.0/r1 ./test --values ./apps/myapp/v1.0.0/r1/examples/default/values.yaml
```

If values are not enough, for example to enable extensions, write a whole deployment
as `examples/<name>/compose.yaml`. It has to name the version it belongs to:

```yaml
name: myapp-example
x-octocompose:
  charts:
    - chart: github.com/myorg/charts/apps/myapp@v1.0.0/r1
      values:
        public_uri: https://myapp.example.com
```

## See Also

- [Chart Maintainers](chart-maintainers.md) - versions, packages, signing keys
- [Features](features.md) - additions that work with every chart
