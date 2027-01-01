# Chart Maintainers

This guide covers scaffolding, authoring, versioning, signing, and publishing
CUE charts in an OctoCompose charts repository (monorepo or standalone).

## Prerequisites: Git SSH signing

Every commit on `main` must be SSH-signed by a key listed in the repository's
`signing/` store (next to `cue.mod/`). Configure Git SSH signing locally:

```bash
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub
git config --global commit.gpgsign true
```

### GitHub repository settings and merging PRs

None of GitHub's web-UI merge buttons preserve a maintainer's SSH signature on
`main`:

- **Merge commit** and **Squash and merge** sign the new commit with GitHub's
  web-flow GPG key (`web-flow@github.com`) rather than a key in `signing/`.
- **Rebase and merge** replays commits with new committer metadata and strips
  their original SSH signatures, leaving unsigned commits on `main` even when
  the branch is fast-forwardable.

For GitHub-hosted chart repositories:

1. In a GitHub ruleset (or branch protection rule) on `main`, enable **Require
   signed commits** (and optionally **Require linear history**) so unsigned
   web-UI rebases cannot land on `main`.
2. `octoctl octo chart push` opens a pull request (from a signed publish branch)
   for review; land it locally with `octoctl octo chart merge` (GitHub
   automatically marks the PR as merged when its commits reach `main`):

```bash
# Squash-merge PR #42 from a local checkout (runs immutability, CUE, and signer checks)
octoctl octo chart merge 42

# Or merge from anywhere without a local checkout using --repo or a full PR URL
octoctl octo chart merge https://github.com/octocompose/charts/pull/42
octoctl octo chart merge --repo github.com/octocompose/charts 42

# Dry-run all checks before merging, or use --strategy merge / ff
octoctl octo chart merge --dry-run 42
octoctl octo chart merge --strategy ff 42
```

After the push, the PR is closed on the forge when possible: squash merges are
commented with the signed merge commit and closed (GitHub cannot mark them
merged), while `ff` and `merge` merges are detected by GitHub itself. A missing
forge token or API failure warns but never fails the command. In a local
checkout on the base branch, octoctl then offers to fast-forward it
(`git pull --ff-only`); `--yes` answers yes automatically.

## Scaffolding a repository or chart

### New charts monorepo

```bash
octoctl octo chart init --repo ./charts --module github.com/myorg/charts
```

This creates:

- `cue.mod/module.cue` - CUE module root so `cue vet`, `cue fmt`, and CUE LSP
  work natively
- `signing/` - trust store populated with your local Git `user.signingkey` as
  maintainer and signer (one UUID, both roles) if configured
- `packages/` - package kinds, one directory per kind (`library/` for reusable
  service packages): `<kind>/<name>/package.cue` (tags + channels) plus
  immutable `<kind>/<name>/<semver>/r<N>/version.cue` (#Service + variants)
- `apps/` - immutable deployable app charts (`<name>/<semver>/r<N>/`)

### New app chart

```bash
octoctl octo chart init charts/apps/myapp/v1.0.0/r1
```

Creates `chart.cue`, `config.cue`, `services.cue`, and
`examples/default/values.yaml`, then validates the example against the chart. If
run outside an existing charts repo, it also initializes `cue.mod/module.cue`
and `signing/`.

All version directory names must be CUE import-path conformant (lowercase
`[a-z0-9]`, `-`, `.`, `_` only).

### Vendor repository (`octo/` layout)

To host a chart inside your own (vendor) repository without touching its git
root, scaffold the `octo/` module root:

```bash
cd myapp-repo
git remote add origin git@github.com:myorg/myapp.git   # if not present yet
octoctl octo chart init --vendor .                       # module defaults to github.com/myorg/myapp/octo
```

This creates `octo/cue.mod/module.cue` (module path
`<host>/<owner>/<repo>/octo`, derived from the `origin` remote or set explicitly
with `--module`), `octo/signing/`, and a first chart at `octo/v1.0.0/r1/`.
`.octo/` is accepted as an alias when reading existing repos, but the scaffold
always creates `octo/`.

Publish rules for the vendor layout are the same as for the monorepo, with all
paths relative to the `octo/` module root:

- `signing/` lives at `octo/signing/` (next to `cue.mod/`), and every commit on
  the default branch must be SSH-signed by an active key listed there.
- Chart versions live at `octo/vX/rN/` (single app) or `octo/apps/<app>/vX/rN/`
  (multiple apps) and are strictly immutable once published.
- The module path must equal the ref's host path (`<host>/<owner>/<repo>/octo`);
  `octo chart push` rejects a mismatch.
- Consumers reference the chart as `<host>/<owner>/<repo>/octo@vX/rN`, or with a
  bare ref `<host>/<owner>/<repo>@vX/rN` which resolves into `octo/`
  automatically.

```bash
# Validate a new vendor version without side effects (CI recipe: use --dry-run)
octoctl octo chart push --dry-run octo/v1.1.0/r1
# Push the publish branch and open a PR for it
octoctl octo chart push octo/v1.1.0/r1
```

## Authoring a chart

### `chart.cue`

Declares chart metadata:

```cue
package myapp

meta: {
	name:        "myapp"
	appVersion:  "1.0.0"
	description: "My application stack"
	maintainers: ["Jane Doe <jane@example.com>"]
}
```

### `config.cue` and `@init(...)` prompt defaults

Define user-facing parameters under `values:`. Fields with a CUE `*default` are
optional for users and emitted as comments during `octo init`; fields without
`*default` are required and prompted interactively.

Use the `@init(...)` field attribute to control `octo init` prompting:

- `@init(default="...")` - keeps a field strictly required in CUE validation,
  while pre-filling a suggested default at the `octo init` prompt.
- `@init(prompt)` - forces `octo init` to prompt for a field that already has a
  CUE `*default`, pre-filling that `*default`.
- `@init(on="values.x.y")` - keeps a field conditional on an earlier answer: it
  is prompted only when `values.x.y` was answered `true` (any case), and emitted
  as a commented line otherwise.

A blank answer keeps the pre-filled default. To clear a string default, answer
`""` or `''`; string fields only, since other kinds have no empty value.

```cue
package myapp

values: {
	public_uri: string & =~"^https?://" @init(default="http://localhost:9001")
	port:       *9001 | int & >0 & <=65535 @init(prompt)
	smtp: {
		host:     string @init(default="mail.example.com")
		from:     string @init(default="myapp@example.com")
		reply_to: *from | string @init(default="myapp@example.com")
		port:     *587 | int & >0 & <=65535
	}
}
```

### `services.cue` and engine-specific files

App charts import a package (`packages/<kind>/<name>:pkg`) and pick one of its
tags; moving a tag later is a one-line diff in the package's `package.cue`:

```cue
package myapp

import (
	pg "github.com/octocompose/charts/packages/library/postgres:pkg"
	vk "github.com/octocompose/charts/packages/library/valkey:pkg"
)

secrets: {
	app_secret: {
		"x-octocompose": generate: "urlsafe:64"
	}
	smtp_password: {
		"x-octocompose": prompt: "SMTP password"
	}
}

services: {
	postgres: pg.tags."v15" & {
		networks: ["app"]
	}
	valkey: vk.tags."v8" & {
		networks: ["app"]
	}
	web: {
		image:   *"docker.io/myorg/myapp:1.0.0" | string
		restart: *"always" | string
		networks: ["app"]
		secrets: ["app_secret", "smtp_password"]
		environment: {
			PUBLIC_URI: values.public_uri
			PORT:       "\(values.port)"
		}
	}
}

networks: app: {}
```

See [Packages](#packages) for the package layout and how to move
a tag or add a variant.

- Supported `x-octocompose.generate` formats: `urlsafe:<len>`, `password:<len>`,
  and `hex:<len>`.
- Apps that cannot read secret files can use an `environment:` secret instead:
  `db_password: { environment: "DB_PASSWORD", "x-octocompose": generate: "urlsafe:32" }`
  makes `octoctl` inject the decrypted value as `DB_PASSWORD` into the operator
  process at deploy time, so the service can reference `${DB_PASSWORD}`. The
  `file:` pattern (with a `*_FILE` variable in the app) remains recommended;
  `environment:` values are visible via `/proc/<pid>/environ`.
- For engine-specific overrides, add a sibling file with a CUE build attribute
  before `package`, e.g. `services.incus.cue` starting with `@if(incus)`.
- Migrations belong in a [lifecycle phase](#lifecycle-phases-lifecyclecue); a
  one-off stays `octoctl octo run --rm <service> <command>`.

### Lifecycle phases (`lifecycle.cue`)

A chart declares the steps its deployment has to run around a transaction - a
schema migration, a first-boot bootstrap, a DNS record - as one-shot containers,
at its own top level (`lifecycle.cue` is only the conventional file name):

```cue
package myapp

lifecycle: {
	steps: {
		migrate: {
			image:   "docker.io/myorg/myapp:1.0.0"
			volumes: ["pgdata:/var/lib/postgresql/data"]
			command: ["myapp", "migrate", "up"]
			depends_on: ["postgres"]
		}
		zone: {
			service: "web" // run with web's image and volumes instead
			command: ["sh", "-c", "zone create if not exists"]
			networks: ["app"]
			secrets: ["app_secret"]
		}
	}
	run: {
		"pre-upgrade":  ["migrate"]
		"post-install": ["zone"]
		test:           ["zone"]
	}
}
```

- Nine phase names, and no others: `pre-install`, `post-install`, `pre-upgrade`,
  `post-upgrade`, `pre-rollback`, `post-rollback`, `pre-delete`, `post-delete`,
  `test`. Only `pre-upgrade`, `post-upgrade` and `test` have callers today
  (`octo upgrade` and `octo test`); install, delete and rollback are declared,
  validated and rendered, and run once their parts land.
- A step carries `image` and `volumes`, or `service` to inherit both from one of
  the chart's services. It also takes `command` (required), `entrypoint`,
  `user`, `working_dir`, `environment`, `secrets`, `networks` and `depends_on`,
  which names project services.
- A deployment declares its own steps under its `x-octocompose` block - it is a
  Compose file, so that is the only place an `octoctl` key may sit - and there
  it also lists what to skip:

  ```yaml
  x-octocompose:
    lifecycle:
      steps:
        report:
          image: busybox:1.36
          volumes: ["data:/data"]
          command: ["sh", "-c", "ls /data"]
      run:
        "post-upgrade": ["myapp/migrate", "report"]
    skip: ["myapp/zone"]
  ```

- Steps are addressed `<chart>/<step>` (`myapp/migrate`). A deployment runs
  another chart's step from its own `run` list by using that address, and drops
  steps it does not want with `skip`. A chart's own `x-octocompose` must not
  carry `lifecycle` or `skip`; `octoctl` rejects those rather than ignore them.
  A `skip` address that no chart or deployment declares is an error.
- A step's own `image` and `volumes` get the same registry rewrites and
  host-path resolution as the deployment's services.
- `octoctl` renders each phase to `builds/<target>/octo_phases/<phase>.yaml` and
  runs a step as `run --rm <phase>-<n>` with the project's `compose.yaml` beside
  it, so the step sees the project's volumes, networks and secrets, and
  `depends_on` gates it on a healthy service. Steps never appear in
  `compose.yaml`: `up` cannot start one by accident.
- The first failing step stops the phase, and the error names the step and the
  phase file, which is also the command to re-run it by hand:
  `-f builds/<target>/octo_phases/post-upgrade.yaml run --rm post-upgrade-1`.
- `octo test` is the exception: it runs every `test` step against the running
  stack and reports them all - a passing step prints `ok <address>`, a failing
  one prints its captured output and exit code - and exits 1 if any failed.
  Test steps run with `--no-deps` (a test observes, it does not create), the
  command refuses with exit 2 when the project is not up rather than starting
  it, and a deployment with no `test` steps exits 0 with
  `no test steps declared`. A chart's test verifies what the deployment
  promises, like the zone a pdns chart created:

  ```cue
  lifecycle: {
  	steps: zoneExists: {
  		service: "web"
  		command: ["sh", "-c", "pdnsutil zone list-all | grep -qx example.com."]
  	}
  	run: test: ["zoneExists"]
  }
  ```
- A step runs every time its phase runs; making it idempotent is the chart's job
  ("create if not exists", a migration tool's own state).
- `pre_start`/`post_start` are Compose Spec hooks (compose-spec #656): `octoctl`
  renders them into `compose.yaml`, and the engine executes them at bring-up.
  `incus-compose` executes them, and so does Docker Compose v5.8.1 (verified
  live 2026-12-24, also via podman's compose provider); older providers accept
  and ignore them. Use phases for anything that must run on every engine
  regardless of provider version.

### Step gating (`when`)

A step can gate on render-time predicates so it runs only when the render
carries the matching context - version upgrades, manual runs:

```cue
lifecycle: {
	steps: "db-migrate": {
		image:   "ghcr.io/example/postgres-upgrade:latest"
		volumes: ["pgdata:/var/lib/postgresql/data"]
		command: ["sh", "-c", "major-upgrade.sh"]
		when: ["major-upgrade", "manual"]
	}
	run: "pre-upgrade": ["db-migrate"]
}
```

- `when` is a list of predicates; the step runs when ANY listed predicate is
  true. Absent `when`: the step runs whenever its phase runs.
- `major-upgrade`: the render carries `from`/`to` for this chart and the
  semver major differs (`v3.x` -> `v4.x`).
- `minor-upgrade`: major is equal and the semver minor differs (`v1.0` ->
  `v1.1`). Patch-only and revision-only (`r1` -> `r2`) changes match neither
  version predicate.
- `manual`: the render was marked manual via `octo upgrade --force`.
- `octo upgrade` pushes per-chart `from`/`to` context on preflight step
  renders, apply step renders, and the final combination render - but only
  for the chart whose version steps. Other charts' version-gated steps
  evaluate false and drop. Rollback, backup, current-state, and post-upgrade
  renders carry no context, so version-gated steps never run there.
- `octo upgrade --force` sets the manual context on every render. With
  version steps planned, manual-gated steps join the phase files alongside
  version-gated ones. With no version steps (already up to date), `--force`
  still renders and runs `pre-upgrade`/`post-upgrade` phases - this is the
  manual out-of-band migration run.
- An empty `when: []` is a collect-time error: a step that can never run is
  a typo. Unknown predicate strings are rejected at schema validate time.
- Steps never enter `compose.yaml`; phase files are separate. There is no
  build-reuse hazard - a plain render after a manual run rewrites the phase
  files without the manual-gated steps.

### Warnings, deprecations and info

Charts can surface print-only advice, deprecation notices, and post-deploy next
steps without failing any command. All three forms are evaluated by CUE with the
user's `values` unified in, so standard CUE interpolation and conditionals work:

1. **Chart-level lists** under `"x-octocompose"` (`warnings`, `deprecations`,
   `info`) - evaluated with `values`, stripped before writing `compose.yaml`:

   ```cue
   "x-octocompose": {
   	if values.admin {
   		warnings: ["Disable \"Allow user sign up\" (admin settings) right after creating your user."]
   	}
   	deprecations: ["values.legacy_mode will be removed in v2."]
   	info: ["Point your clients' DNS at \(values.prefix)dnscrypt-proxy."]
   }
   ```

2. **Value-level `@deprecated(...)`** on a prompted `values` field - prints
   `deprecated: <text>, still accepted` above that field's `octo init` prompt:

   ```cue
   admin_port: *80 | int @init(prompt) @deprecated(use values.ports.admin."80")
   ```

3. **Package tag deprecation** under `services.<name>."x-octocompose".deprecated`
   in `packages/<kind>/<name>/package.cue` - unifies into every app that binds
   the tag without touching immutable `<semver>/r<N>/version.cue` files:

   ```cue
   tags: {
   	"v12": v12.#Service & {
   		"x-octocompose": deprecated: "MariaDB 12.x is EOL upstream; bind tag \"v13\"."
   	}
   }
   ```

Messages are deduplicated and printed in deterministic order (`warning:`,
`deprecated:`, `info:`). On `octoctl up`, warnings and deprecations print to
stderr at render time, and `info` prints to stderr only after the engine
succeeds. `octo init`, `octo config validate|show|diff`, and `octo upgrade`
surface all three kinds.

### Optional extensions (`extensions/`)

Charts can ship optional modules as subdirectories under `extensions/<name>/`
(including nested groups such as `extensions/web/drawio/` -> `web/drawio`) using
the **same CUE package name** as the parent release directory:

```text
apps/opencloud/v1.0.0/r1/
  chart.cue
  config.cue
  services.cue
  extensions/
    collabora/
      collabora.cue         # package opencloud
      collabora.incus.cue   # optional @if(incus) overlay
    web/
      drawio/
        drawio.cue          # package opencloud -> enabled as "web/drawio"
```

- Every directory under `extensions/` containing at least one loadable `.cue`
  file is auto-discovered; grouping-only directories without `.cue` files are
  skipped.
- Optionally document descriptions and `octo init` defaults under
  `meta.extensions` in `chart.cue`:

```cue
meta: {
	name:       "opencloud"
	appVersion: "1.0.0"
	extensions: {
		collabora: {
			description: "Collabora Online office suite"
			default:     true
		}
		"web/drawio": {
			description: "Draw.io web extension"
		}
	}
}
```

- `octoctl` loads the base chart and all enabled extensions in **one single CUE
  instance**, so hidden structs can aggregate shared lists or joined strings
  across extensions before comprehensions evaluate:

```cue
// In r1/services.cue
_opencloudVolumes: base: "opencloud-data:/var/lib/opencloud"
services: opencloud: volumes: [for _, v in _opencloudVolumes {v}]

// In r1/extensions/clamav/clamav.cue
_opencloudVolumes: clamav: "clamav-socket:/var/run/clamav"
```

- `octo chart push`, `octo chart merge`, and `octo chart copy` validate the
  base chart, every discovered extension against base, and every key in
  `meta.extensions`.

### Runtime extensions (`octoctl.extensions`)

A chart version is signed and pinned, but the `octoctl` rendering it is whatever
the deployment runs. A chart that needs a field or a service only on binaries
that support it declares the handshake and gates on a name:

```cue
// chart.cue
octoctl: extensions: *[] | [...string]

// services.cue
import "list"

services: opencloud: image: "opencloud:latest"

if list.Contains(octoctl.extensions, "forge") {
	services: forge: image: "forge:latest"
}
```

- `octoctl.extensions` belongs to `octoctl`: the binary fills it with the
  extension names it was built with, and no flag, environment variable or user
  setting changes it.
- The `*[]` default is required, not stylistic. It keeps the chart valid on its
  own, so `octo chart push`, `octo verify` and `octo chart copy` validate it,
  and an `octoctl` without the name renders the chart without the gated parts.
- Claiming a name the binary lacks fails with `incompatible list lengths`
  instead of rendering short; claiming one it carries is a match, not an
  override. That is a way to require a name, not to influence `octoctl`.
- The list never reaches `compose.yaml`: only Compose keys are lifted out of a
  chart.
- Names are opaque and lowercase (`[a-z0-9][a-z0-9-]*`); the chart that gates on
  a name is what gives it meaning.

A whole file can be gated on a name instead, with a file attribute:

```cue
// forge.cue
@hasExtension("forge")

package opencloud

services: forge: image: "forge:latest"
```

- One name per attribute; repeat the attribute for more, and all of them must be
  present. There is no negation, so a chart can add a file but not substitute
  one.
- The attribute belongs at the top of the file. On a field it cannot gate
  anything, and `octoctl` reports it instead of ignoring it.

### `examples/<name>/values.yaml`

Every app version directory should include at least one example under
`examples/`. Two layouts are accepted:

```yaml
# examples/default/values.yaml - the normal case: just the chart values
port: 8080
timezone: Europe/Vienna
```

```yaml
# examples/advanced/compose.yaml - only when values cannot express it:
# per-chart extensions:, the x-octocompose.octoctl block, several charts in
# one deployment, or extra plain Compose services next to a chart
name: penpot-advanced
x-octocompose:
  charts:
    - chart: octocompose.dev/v1/apps/penpot@v2.19.5/r1
      values:
        public_uri: https://penpot.example.com
```

- A deployment example's chart refs into the chart's own repo must be pinned to
  the directory's own `@<semver>/r<N>`; bare refs are rejected.
- An `examples/` directory that exists but holds no example fails validation.

`octoctl octo chart push` and `octo chart merge` render and validate every
example against the chart before publishing. Consume a values example with
`octoctl octo init <chart-ref> --values <chart-dir>/examples/<name>/values.yaml`.

### Prefix rule for multi-chart deployments

A deployment can instantiate several charts side by side, and two instances of
the same chart with different `values.prefix`. Every service, network, volume,
and secret name a chart defines must derive from `values.prefix` (all `apps/`
charts default one), because a name defined by two chart instances is a render
error.

## Packages

A package is one reusable service (postgres, mariadb, valkey, ...) split into an
immutable version history and one mutable binding file. Any directory under
`packages/` is a kind, and each kind carries the same rules; `library/` is the
one that ships and the rest of this section uses it:

```text
packages/library/mariadb/
  package.cue              package pkg - tag bindings + channels (the mutable surface)
  v12.3.4/r1/version.cue   package ver - #Service (immutable)
  v13.1.2/r1/version.cue   package ver - #Service + its variants (immutable)
```

```cue
// packages/library/mariadb/v13.1.2/r1/version.cue
package ver

#Service: {
	image:   *"docker.io/library/mariadb:13.1.2" | string
	restart: *"always" | string
	...
}

variants: {
	"resolute": #Service & {image: "docker.io/library/mariadb:13.1.2-resolute"}
}
```

```cue
// packages/library/mariadb/package.cue
package pkg

import (
	v12 "github.com/octocompose/charts/packages/library/mariadb/v12.3.4/r1:ver"
	v13 "github.com/octocompose/charts/packages/library/mariadb/v13.1.2/r1:ver"
)

tags: {
	"v12":           v12.#Service
	"v13":           v13.#Service
	"latest":        v13.#Service
	"v13-ubuntu":    v13.variants."resolute"
	"latest-ubuntu": v13.variants."resolute"
}

channels: {
	ubuntu: ["resolute", "noble", "jammy", "focal", "bionic", "xenial"]
}
```

- **`pkg` above, `ver` below.** `package.cue` declares `package pkg`, every
  `.cue` file in a version dir declares `package ver`. The split is
  load-bearing: the same name on both sides of the package boundary is a CUE
  import cycle, and a version file drifted to `pkg` only fails to load once a
  tag happens to import it. `octo chart merge` and `octo verify` read the clause
  and reject the drift.
- **Quote every tag and variant key.** A bare label that matches an import alias
  shadows it, and a dotted label (`alpine3.24:`) does not even parse; the quoted
  forms always resolve.
- **Import paths cannot be relative.** `package.cue` pins the module path
  (`github.com/octocompose/charts`); a fork or mirror must patch the imports.
- **Version dirs are immutable** like app releases. Adding a variant to a
  released version is a new revision:

```bash
octoctl octo chart copy packages/library/mariadb/v13.1.2/r1 r2
# edit r2/version.cue, then re-point the tags in package.cue
```

Apps pinned at `r1` stay untouched until a tag they consume moves.

- **Tags are explicit bindings, not queries.** Every tag move is a one-line,
  reviewable diff in `package.cue` - the diff is the changelog. A tag key
  carries no dot, so it can never be mistaken for a version.
- **Channels** map a flavor (`ubuntu`) to the variant codenames it may bind; a
  flavor absent from the map matches only by exact variant name.
- **Escape hatch:** an app that wants to be deliberately stuck imports the
  version dir itself (`.../packages/library/postgres/v19.0.0/r1:ver`) and picks
  `variants."alpine"` directly, with no manifest in between.

Inspect a package (the JSON form is what `scripts/check.py` consumes):

```bash
octoctl octo chart package packages/library/mariadb          # human summary
octoctl octo chart package packages/library/mariadb --json  # tags with resolved images, versions with variants, channels
```

## Features (`features/`)

A repository can ship reusable features as CUE packages under
`features/<name>/r<N>/`; `octoctl` renders the active ones as Compose overlays
next to the chart output. Charts declare `candidates` from a feature package so
`octo init` proposes the right services. The contract, the shipped features, and
how to write one: see [Features](features.md).

## Versioning and immutability

Released directories under `apps/` and package version dirs under
`packages/<kind>/<name>/<semver>/r<N>/` are **strictly immutable** (enforced by
`octo chart push`, `octo chart merge`, and the repository's CI immutability
workflow). Never edit an already-published `<semver>/r<N>/` directory; a
package's `package.cue` stays editable, so moving a tag is not an immutability
question.

To create a new packaging revision (`r2`) or a new upstream version
(`v1.1.0/r1`):

```bash
# Packaging fix under the same upstream version
octoctl octo chart copy charts/apps/penpot/v2.19.5/r1 r2

# New upstream SemVer (also updates appVersion, image tags of the old version
# in services.cue, and the chart's own refs in examples/)
octoctl octo chart copy charts/apps/penpot/v2.19.5/r2 v2.20.0/r1
```

Omit the new version and `octo chart copy` gathers what goes into it: open
pull requests publishing the app, local changes under the app directory, and the
highest upstream SemVer tag of the chart's first service image. It suggests
`r<N+1>` of the current SemVer, or the upstream tag at `r1` when that tag is
newer, then prompts for both values:

```bash
octoctl octo chart copy charts/apps/penpot/v2.19.5/r2
```

Edit the new directory, then validate and publish.

## Validating and publishing (`octo chart push`)

Run a dry run first (also usable in CI):

```bash
octoctl octo chart push --dry-run charts/apps/penpot/v2.19.5/r2
```

`octo chart push` performs four checks in order:

1. Validates the `<semver>/r<N>` path and CUE package, plus every example under
   `examples/` (`*/values.yaml`, `*/compose.yaml`).
2. Fetches `--remote` (default `origin`) and aborts if the version directory
   already exists remotely.
3. Verifies that your `user.signingkey` is present and active in the `signing/`
   store next to `cue.mod/` (at the git root for a monorepo, under `octo/` for
   a vendor repo).
4. Without `--dry-run`, stages _only_ the new version directory (git-root
   relative, e.g. `octo/v1.1.0/r1` for a vendor repo), creates an SSH-signed
   commit (`git commit -S`), and pushes `HEAD`.

Publish when ready:

```bash
octoctl octo chart push charts/apps/penpot/v2.19.5/r2
```

### Publishing a whole monorepo

Changes that span apps - a package bump under `packages/`, a new signer - are
pushed as one partitioned batch, pointed at the monorepo root (or any directory
inside it):

```bash
octoctl octo chart push --dry-run .   # show the buckets, validate the module
octoctl octo chart push .
```

The pending changes under the directory are split into one repo-wide bucket and
one bucket per `apps/<name>`, then each bucket gets its own signed commit,
branch, and PR - the repo-wide one first, with the app PRs noting their
dependency on it. The module is vetted and every chart version validated once,
before any branch is pushed. See
[the CLI reference](cli-reference/init-and-push.md#pushing-a-whole-monorepo) for
the bucket and branch rules.

## Managing `signing/`

Each authorized key lives at `signing/<role>/<uuid>/<version>/key.pub` under the
module root, with optional `comment`, `expiry`, and `scopes` files. Roles are
`signer` (ordinary history commits) and `maintainer` (store edits - changes to
`signing/` itself). Never delete key entries so historical commits remain
verifiable:

- **Adding or rotating a key:** Create `signing/<role>/<uuid>/1/key.pub` (generate
  a fresh UUID, version starts at 1) with the OpenSSH public key line, optionally
  a `comment` file, then commit with an **already-trusted active maintainer** key
  (`git commit -S`) and merge. Store edits are maintainer-signed by chain rule.
  Downstream deployments walking `<old-revision>..HEAD` on `octo pull` or
  `octo upgrade` accept the new key and update their `signers-hash` pin
  automatically when the `signing/` tree hash changes - no key copies are made.
- **Revoking a key:** Use `octoctl octo chart revoke` on a branch and open a PR
  for 4-eye review. The target is a `SHA256:<fingerprint>` or a
  `role/uuid[/version]` path. A key cannot sign its own revocation commit; sign
  with a different active maintainer key:

```bash
git checkout -b revoke/yubikey-1
octoctl octo chart revoke signer/<uuid> \
  --until 2026-12-08T02:00:00Z \
  --reason "rotated yubikey"
git push -u origin revoke/yubikey-1
```

Revocation writes an `expiry` file next to `key.pub` (RFC 3339 UTC cutoff on
line 1, optional reason on line 2). Once revoked, a key fingerprint can never be
un-revoked or deleted, and `--until` can never be moved past the original
revocation commit's timestamp. Use `--dry-run` first to inspect valid vs
invalidated commits and any affected `apps/` releases after `--until`.
