---
date: "2026-12-12T19:10:00Z"
dateCreated: "2026-12-12T19:10:00Z"
description: Features are reusable CUE packages shipped by a chart repository and applied as Compose overlays - activated per operator and context, prompted by octo init, with the shipped incus-network, incus-storage, and incus-templated features.
editor: markdown
published: true
tags: []
title: Features
leafwiki_id: octoFeat1
leafwiki_title: Features
leafwiki_created_at: "2026-12-12T19:10:00Z"
leafwiki_updated_at: "2026-12-12T19:10:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Features

A feature is a reusable CUE package shipped by a chart repository under
`features/<name>/r<N>/`. Activated per deployment, operator, and context, it
renders as a Compose overlay applied next to the chart's output: one feature can
carry prompted global values and per-service values, and contribute anything a
Compose file can express - without per-chart adapters.

The feature is a normal CUE package, so chart authors consume the same
definitions octoctl applies:

```cue
import netfeat "github.com/octocompose/charts/features/incus-network/r1:incusnetwork"
```

## Activation and values

A feature is active for every operator and context that carries a block under
`x-octocompose.octoctl.features`; targets without a block never see it. The
block's presence is the whole activation - its `values` carry the answers:

```yaml
x-octocompose:
  octoctl:
    features:
      incus-network:
        incus:
          ict-daily-dev01-develop: # operator -> context
            values:
              global:
                network:
                  subnet: 10.88.4.1/24
                  gateway: 10.88.4.1
              services:
                pdns-mariadb:
                  ipv4: 10.88.4.11
                pdns:
                  ipv4: 10.88.4.10
```

`octo init` prompts the values itself: the global block once, then a
multi-select of services (the chart's `candidates` when declared, otherwise
every rendered service) with nothing preselected, then the chosen services'
per-service fields. Unanswered fields are left commented rather than written as
defaults, and inactive features prompt nothing and write nothing. Writing the
block by hand works the same way.

## What lands on disk

Every render writes `compose.yaml` plus one `compose.<feature>.yaml` per active
feature into `builds/<target>/<project>/` - staging builds during `octo upgrade`
included - and invokes the engine with

```text
-f compose.yaml -f compose.incus-network.yaml ...
```

base first, overlays sorted by feature name. `octoctl octo config show` prints
the merged result of base plus overlays. Removing a feature's block and
re-rendering simply stops writing its overlay; there is no cleanup step.

## The feature contract

`#Feature` is the part octoctl reads. `features/incus-network/r1/feature.cue`,
abridged:

```cue
package incusnetwork

#Feature: {
	// The schema of the deployment block's `values`: octoctl fills it and
	// validates it concretely before rendering anything.
	#Values: {
		global: {
			network: {
				name:    *"default" | string // compose network key
				subnet:  *"" | string @init(prompt)
				gateway: *"" | string @init(prompt)
				nat:     *true | bool @init(prompt)
			}
		}
		services: [string]: #Svc
	}

	// Rendered into the overlay's root.
	#Project: {out: ...}

	// Evaluated once per rendered service; `s` is one #Values.services entry.
	#Service: {s: #Svc, out: ...}

	// Optional schema of the block's own (non-values) keys.
	context?: {...}
}
```

Three rules keep a feature predictable:

- `#Values` is schema only. A field marked `@init(prompt)` is prompted by
  `octo init`; fields left at their defaults render nothing.
- `#Project` and `#Service` read `#Values` and emit guarded fields - an
  unanswered feature renders an empty overlay, which is skipped.
- A per-service `volumes` pattern is pre-filled by `octo init` with the
  service's mounted compose volumes, so their sub-fields can be prompted.

## Shipped features

### incus-network

One Incus-managed network with a CIDR, plus static addresses for the services
attached to it. `#Project` annotates the compose network
(`networks.<name>.x-incus`: `ipv4.address`, `ipv4.gateway`, `ipv4.nat`);
`#Service` attaches services at their address
(`services.<name>.networks.<name>.ipv4_address`).

A static address requires the network's `subnet` and `gateway` - incus-compose
rejects a NIC with `ipv4.address` on a network with no CIDR, so the combination
already fails at render time with the offending field named.

### incus-storage

Places the deployment's compose volumes on one Incus storage pool, with optional
per-volume sizes. `#Project` annotates every volume a service names:
`x-incus-compose: {pool: ...}` selects the pool, `x-incus: {size: ...}` the
size. The pool must already exist; incus-compose does not create pools.

### incus-templated

Per-service label payloads for the
[incus-templated](https://templated.incus-compose.org/) sidecar. The block
carries its label `targets` next to `values`, and every payload key must be one
of them. A string payload becomes the bare label
(`caddy-external: example.com`), a struct payload its dotted sub-keys
(`caddy-external.0.domain: example.com`).

## Chart side: candidates

Charts whose services deserve per-service values declare `candidates`, so
`octo init` proposes rather than interrogates:

```cue
// apps/pdns/v5.1.5/r1/chart.cue
import netfeat "github.com/octocompose/charts/features/incus-network/r1:incusnetwork"

candidates: netfeat.#Candidates & {
	services: [
		"\(values.prefix)mariadb",
		"\(_app)",
		"\(values.prefix)dnscrypt-proxy",
	]
}
```

## Writing a feature

Two rules of thumb from the shipped packages:

- Keep the small reusable shapes (`#Network`, `#Attach`, `#Pool`) in the feature
  package that needs them - duplicating two tiny structs beats a third package
  both depend on.
- An overlay can express anything a Compose file can, but keep new features to
  networks and volume/pool annotations until a real use case says otherwise.
