# Chart Maintainers

How to set up a chart repository, publish versions and manage signing keys. For
the content of a chart see [Chart Authoring](chart-authoring.md).

## Set up signing

```bash
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519
git config --global commit.gpgsign true
```

## Create a repository

### For several charts

```bash
octoctl octo chart init --repo ./charts --module github.com/myorg/charts
cd charts
git init -b main
octoctl octo chart init apps/myapp/v1.0.0/r1
git add -A
git commit -S -m "Initial commit"
```

Your signing key is added as maintainer and signer. **The first commit has to
contain `signing/` and be signed by a key in it**, because all later trust starts
there.

### Inside an application repository

```bash
cd myapp
octoctl octo chart init --vendor .
```

This creates `octo/` with a first chart at `octo/v1.0.0/r1/`. The module path comes
from the `origin` remote, or from `--module`.

Verification starts at the first commit of the branch. A repository with older,
unsigned history fails, so this layout suits repositories that were signed from the
start. Otherwise use a separate charts repository.

## Publish a version

```bash
# 1. copy the last one
octoctl octo chart copy apps/penpot/v2.20.0/r1 v2.20.1/r1   # new application version
octoctl octo chart copy apps/penpot/v2.20.1/r1 r2           # packaging fix

# 2. edit, then check
octoctl octo verify --dir .
octoctl octo chart push --dry-run apps/penpot/v2.20.1/r2

# 3. open a pull request
octoctl octo chart push apps/penpot/v2.20.1/r2

# 4. a maintainer lands it
octoctl octo chart merge 42
```

Without a new version, `octo chart copy` looks at open pull requests and the
newest image tag and suggests one.

To publish changes across several apps or packages, push the whole repository. Each
app gets its own pull request, everything shared goes into one more:

```bash
octoctl octo chart push --dry-run .
octoctl octo chart push .
```

All flags: [`octo chart`](cli-reference/chart.md).

### Do not merge in the web interface

GitHub signs merges with its own key, and **Rebase and merge** drops the
signatures. Either one breaks verification for everybody who uses the repository.
Merge with `octo chart merge`, which signs with your key.

To be safe, add a ruleset for the branch that requires signed commits. It blocks
unsigned rebases, but not commits signed by GitHub.

## Packages

A package is a service that several charts use, such as a database. Versions never
change. One file, `package.cue`, says which version a tag means:

```text
packages/library/mariadb/
  package.cue                # package pkg, can be edited
  v12.3.4/r1/version.cue     # package ver, never changes
  v13.1.2/r1/version.cue
```

```cue
// v13.1.2/r1/version.cue
package ver

#Service: {
	image:   *"docker.io/library/mariadb:13.1.2" | string
	restart: *"always" | string
	...
}

variants: {
	"noble": #Service & {image: "docker.io/library/mariadb:13.1.2-noble"}
}
```

```cue
// package.cue
package pkg

import (
	v12 "github.com/myorg/charts/packages/library/mariadb/v12.3.4/r1:ver"
	v13 "github.com/myorg/charts/packages/library/mariadb/v13.1.2/r1:ver"
)

tags: {
	"v12":        v12.#Service
	"v13":        v13.#Service
	"latest":     v13.#Service
	"v13-ubuntu": v13.variants."noble"
}

channels: ubuntu: ["noble", "jammy"]
```

Charts use a tag:

```cue
import db "github.com/myorg/charts/packages/library/mariadb:pkg"

services: mariadb: db.tags."v13"
```

- Moving a tag is a one-line change that reviewers can see. It changes what
  published charts render, so `octo chart merge` validates all of them again.
- `channels` lists which variants a flavor such as `ubuntu` may use.
- Quote every tag and variant. `v13` without quotes would mean the import.
- Import paths contain the module path. A fork has to change them.
- To stay on one version, a chart can import the version directory itself.

```bash
octoctl octo chart package packages/library/mariadb
```

prints tags, versions and channels.

## Manage keys

Roles and rules are described in
[Charts and Trust](charts-and-trust.md#keys).

### Add a key

There is no command for chart repositories yet, so add the files:

```bash
id=$(uuidgen | tr A-Z a-z)
mkdir -p signing/signer/$id/1
cp bob.pub signing/signer/$id/1/key.pub
echo "bob" > signing/signer/$id/1/comment

git checkout -b add-bob
git add signing
git commit -S -m "chore(signing): add bob"
```

The commit has to be signed by an active maintainer, and the pull request merged
with `octo chart merge`. Deployments pick up the new key with their next
`octo pull` or `octo upgrade`.

### Revoke a key

```bash
git checkout -b revoke-yubikey-1
octoctl octo chart revoke SHA256:tGQU... --reason "rotated yubikey" --dry-run
octoctl octo chart revoke SHA256:tGQU... --reason "rotated yubikey"
git push -u origin revoke-yubikey-1
```

- Another maintainer has to do this. You cannot revoke the key you sign with.
- `--until` cannot be earlier than the last commit the key signed. The command then
  lists the commits and releases after that time and names the earliest possible one.
- Keep a second maintainer key somewhere safe. With only one, a lost key cannot be
  replaced.

## See Also

- [Chart Authoring](chart-authoring.md)
- [`octo chart`](cli-reference/chart.md)
