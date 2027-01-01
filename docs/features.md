# Features

A feature adds the same thing to any chart of a repository, such as labels for a
reverse proxy. It is a CUE package that renders one extra Compose overlay next to
the output of the chart, so charts do not need to know about it.

## Turn one on

A feature is active for every operator and context that has a block:

```yaml
x-octocompose:
  octoctl:
    features:
      incus-templated:
        incus: # operator
          prod-host: # context
            targets:
              caddy-external: {}
            values:
              services:
                penpot-frontend:
                  caddy-external: penpot.example.com
```

The context is the Incus remote, Podman connection or Docker context of the
target. Remove the block, render again, and the overlay is gone.

`octo init` asks for the values of every feature that has a block for this
operator and context in `~/.config/octocompose/config.yaml`, if the repository of
the chart ships it.

## What you get

```text
builds/prod@incus/my-penpot/
  compose.yaml
  compose.incus-templated.yaml
```

The engine gets both files, overlays sorted by name.
`octoctl octo config show` prints the merged result.

## incus-templated

The feature that
[octocompose/charts](https://github.com/octocompose/charts) ships. It writes the
labels [incus-templated](https://incus-compose.org/templated/) reads to build a
Caddyfile or any other config file.

`targets` lists the label names you use. Each service then sets a value, or
sub-keys:

| In `values.services.<service>`      | Label                            |
| ----------------------------------- | -------------------------------- |
| `caddy-external: example.com`       | `caddy-external: example.com`    |
| `caddy-external: {0.domain: a.com}` | `caddy-external.0.domain: a.com` |

A label name missing from `targets`, or a service the deployment does not have,
is an error.

## Write a feature

Put it into the chart repository as `features/<name>/r<N>/feature.cue`. `octoctl`
uses the highest revision.

```cue
package feature

#Feature: {
	// The schema of the block's `values`.
	#Values: {
		global: domain: string @init(prompt)
		services: [string]: {host: string @init(prompt)}
	}

	// Optional: rendered once, into the root of the overlay.
	#Project: out: {
		networks: default: labels: domain: #Values.global.domain
	}

	// Optional: rendered for each service under #Values.services.
	#Service: {
		s: {host: string}
		out: labels: host: s.host
	}
}
```

- The file is compiled on its own, so it cannot import other packages.
- Fields with `@init(prompt)` are asked by `octo init`.
- Guard optional output with `if`. A feature that renders nothing adds no
  overlay.

### Suggest services

`octo init` lists every service of the chart when it asks where a feature
applies. A chart can shorten that list:

```cue
candidates: services: ["\(values.prefix)frontend"]
```

## See Also

- [Configuration](configuration.md) - the `x-octocompose` block
- [Chart Authoring](chart-authoring.md) - the chart side
