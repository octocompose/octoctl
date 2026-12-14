---
date: "2026-12-08T17:00:00Z"
dateCreated: "2026-12-08T17:00:00Z"
description: "Frequently asked questions about engine differences in octoctl: healthchecks, depends_on conditions, and prompt behavior."
editor: markdown
published: true
tags: []
title: FAQ
leafwiki_id: octoFaq1
leafwiki_title: FAQ
leafwiki_created_at: "2026-12-08T17:00:00Z"
leafwiki_updated_at: "2026-12-08T17:00:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# FAQ

## Does `depends_on: condition: service_healthy` work on every operator?

Yes. `docker compose` and `podman compose` implement it directly, and
`incus-compose` honors it through a sidecar. Support depends on the Compose
implementation behind each operator, not on the engine alone, so verify a new
operator before chart authors rely on it.

**Chart guidance:** always declare an explicit `healthcheck` on services that
others depend on with `service_healthy`. It is what makes the dependency wait
actually work, and it is harmless where the engine would ignore it.

## Why not rely on the image's built-in `HEALTHCHECK` (`disable: false`)?

Docker inherits a Dockerfile `HEALTHCHECK` when the compose service has none.
`podman-compose` does not: a service with `healthcheck: {disable: false}` and no
`test` renders as "no healthcheck configured", and any
`condition: service_healthy` dependent then fails with
`dependency failed to start: container X has no healthcheck configured`. Some
images (e.g. the Immich postgres image) ship no `HEALTHCHECK` at all. Declare
the `test` explicitly in the chart.

## Why does the machine-learning healthcheck need a long `start_period`?

The ML image's `HEALTHCHECK CMD python3 healthcheck.py` ships no timing options,
so the runtime defaults (`start_period: 0`) apply. Model loading takes minutes,
so the container is marked unhealthy before `/ping` answers. Charts should set
an explicit `start_period` (e.g. `10m`) on slow-starting services.

## What does `octo init` ask about, and can prompts show options and help text?

`octo init` prompts only for values that are required (no `*default`) or marked
`@init(prompt)`; everything else is emitted as commented lines in the generated
`compose.yaml`. A field marked `@init(on="values.x.y")` is conditional: it is
prompted only when `values.x.y` was answered `true`, and emitted commented
otherwise. Fields with a CUE doc comment show that comment above the prompt, and
string-disjunction fields (e.g. `*"cpu" | "vaapi" | ...`) show their allowed
values inline:

```text
# Hardware-accelerated video transcoding (docker/hwaccel.transcoding.yml).
values.transcoding ("cpu"|"nvenc"|"quicksync"|"rkmpp"|"vaapi"|"vaapi-wsl") [cpu]:
```

A blank answer keeps the pre-filled default; answering `""` or `''` clears a
string default (only valid if `""` is part of the field's type).
