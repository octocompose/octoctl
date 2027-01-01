# Charts and Trust

A chart is a directory in a Git repository. Every commit that changes the
repository is signed with an SSH key, and the repository itself says which keys
may sign. There is no chart registry and no GPG.

## Chart references

```text
github.com/octocompose/charts/apps/penpot@v2.20.1/r1
\_____________ _____________/ \____ ____/ \__ __/ \/
          repository              path    version  revision
```

`v2.20.1` is the version of the application, `r1` the revision of its packaging.

| Reference                                    | Means                                           |
| -------------------------------------------- | ----------------------------------------------- |
| `.../apps/penpot`                            | Newest stable version                           |
| `.../apps/penpot@v2.20.1`                    | Newest revision of `v2.20.1`                    |
| `.../apps/penpot@v2.20.1/r1`                 | Exactly this one                                |
| `git.example.com/org/charts.git/apps/penpot` | Own Git server, `.git` ends the repository part |
| `github.com/myorg/myapp`                     | The chart in the `octo/` directory of `myapp`   |
| `octocompose.dev/v1/apps/penpot`             | [Vanity name](#vanity-names) for a repository   |
| `./charts/apps/penpot/v2.20.1/r1`            | Local directory, not verified                   |

The version always follows an `@`.

## What a deployment pins

```text
signing/                                  # keys of this deployment
octocompose/
  sources/github.com/octocompose/charts/
    url                                   # https://github.com/octocompose/charts.git
    branch                                # v1
    revision                              # full commit ID
    signers-hash                          # Git tree ID of signing/ in that commit
  targets/default@incus/
    versions/github.com/octocompose/charts/
      apps/penpot                         # v2.20.1/r1
```

- All charts of one repository share its commit and branch.
- Each target has its own chart versions.
- `signers-hash` stands for the complete set of trusted keys. The keys are not
  copied.

## Two chains of trust

```mermaid
flowchart LR
    subgraph C["Chart repository"]
        CK["signing/<br/>keys of the chart authors"] --> CC["signed commits"]
    end
    subgraph D["Your deployment"]
        DK["signing/<br/>your keys"] --> DC["signed commits"]
        PIN["revision + signers-hash"]
    end
    CC -->|"pinned by"| PIN
```

The authors of a chart decide who may change the chart. You decide who may change
your deployment. The pin connects the two, and nobody needs a key in both.

### Keys

```text
signing/<role>/<uuid>/<version>/
  key.pub
  comment     # optional
  expiry      # present once revoked
```

| Role         | May sign                       |
| ------------ | ------------------------------ |
| `signer`     | Ordinary commits               |
| `maintainer` | Commits that change `signing/` |

Hardware keys (`sk-ssh-ed25519@openssh.com`) work like any other SSH key.

### Rules for every commit

- The first commit brings the first keys and is signed by one of them.
- Every later commit is signed by a key that was active before it.
- Changes to `signing/` need a maintainer.
- Keys are never removed or replaced, only revoked. Old commits stay verifiable.
- At least one maintainer stays active.

### Revoked keys

A revoked key has an `expiry` file with a time, and a reason if you like:

```text
2026-12-08T02:00:00Z
rotated yubikey
```

Commits up to that time stay valid. Later ones are refused. The time can be moved
to an earlier one, never to a later one, and not to before a commit the key has
already signed in this history. If a stolen key did sign something, that commit is
part of the history and revoking does not take it back.

### What the walk covers

Verification follows the first parent of each commit, which is the line your
branch was on. For a merge, it checks the merge commit and not the commits of the
merged branch. Whoever signs a merge vouches for all of it.

## What is verified, when

| Command                                                   | Chart repository                        | Your deployment       |
| --------------------------------------------------------- | --------------------------------------- | --------------------- |
| `octo init <chart-ref>`                                   | From the first commit, then asks you    | New, signed           |
| `octo pull`, `octo upgrade`                               | From the pinned commit to the new one   | From the first commit |
| `octo verify`                                             | From the first commit to the pinned one | From the first commit |
| `octo verify --repo <repo>`                               | Every branch and tag, and every chart   | No                    |
| `up`, `octo test` and others that render                  | From the first commit to the pinned one | **Last commit only**  |
| All other engine commands and `octo backup`               | Only if there is no build yet           | **Last commit only**  |
| `octo secrets`, `octo trust`, `octo init` in a deployment | No                                      | From the first commit |

Four things to know:

- **These commands check only the last commit**, against the keys of the commit
  before it. That takes about a millisecond, so scripts can call `octoctl` often. It
  does not find a bad commit further back, such as one where a stranger added a key
  or deleted `signing/`. Run `octoctl octo verify` after you pull changes.
- **If that check fails, none of them runs**, not even `down`. Nothing is
  rendered and no secret is decrypted. There is no flag to skip it:
  [repair the repository with Git](faq.md#a-command-refuses-my-deployment-repository-why).
- **Uncommitted changes are not checked.** `up` runs the files that are there. It
  warns and names the changed files. A plain Compose project without `signing/` is
  not checked at all.
- `octo init` can only show you who signed the chart repository. Whether that is
  the right key is your decision, so compare the fingerprint with one you got
  elsewhere. `--yes` skips the question.

`octoctl` also refuses a chart repository that no longer contains the pinned
commit, as after a force push.

## Who may change a deployment

`octo init` adds your key as maintainer and signer. To add a colleague:

```bash
octoctl octo trust add github:bob        # the SSH signing keys on GitHub
octoctl octo trust add ./bob.pub
octoctl octo trust list
octoctl octo trust remove --reason "left the team" SHA256:14fWY...
```

These keys allow signing commits. They are not the keys that decrypt
[secrets](secrets.md#who-can-decrypt).

## Repository layouts

### Charts repository

```text
charts/
  cue.mod/module.cue            # module: "github.com/octocompose/charts"
  signing/
  apps/                         # charts
    penpot/v2.20.1/r1/
  packages/                     # services that charts share
    library/postgres/
      package.cue
      v15.20.0/r1/version.cue
  features/                     # see Features
    incus-templated/r1/feature.cue
```

A published `<version>/r<N>` directory never changes. A fix is a new revision.
`octo chart push` and `octo chart merge` enforce this for `apps/` and `packages/`.

### Chart inside an application repository

An application can carry its own chart in one directory, `octo/`:

```text
myapp/
  src/ ...
  octo/
    cue.mod/module.cue          # module: "github.com/myorg/myapp/octo"
    signing/
    v3.4.2/r1/
```

`signing/` sits next to `cue.mod/`, but the rules cover the whole repository: every
commit on the branch has to be signed by a key in `octo/signing/`, including those
that only touch `src/`.

## Vanity names

`octocompose.dev/v1/apps/penpot` is short for a chart in
`github.com/octocompose/charts`, branch `v1`. For a host that is not a known forge
(`github.com`, `gitlab.com`, `codeberg.org`, `bitbucket.org`, `sourcehut.org`),
`octoctl` requests `https://<host>/<path>?octo-get=1`, from the longest path to the
shortest, and expects:

```html
<meta
  name="octo-import"
  content="octocompose.dev/v1 git https://github.com/octocompose/charts.git v1"
/>
```

| Field                                       | Meaning                                       |
| ------------------------------------------- | --------------------------------------------- |
| `octocompose.dev/v1`                        | The requested path                            |
| `git`                                       | Always `git`                                  |
| `https://github.com/octocompose/charts.git` | The repository                                |
| `v1`                                        | Branch, optional. Default: the default branch |

- Pins use the real repository, so both spellings mean the same chart.
- HTTPS is required, except on loopback addresses.
- A deployment uses one branch per repository. A second one is an error.
- The host only names the repository. The signatures are still checked.

## Cache

Chart repositories are cloned to `~/.cache/octocompose/repos/`
(`~/Library/Caches` on macOS, `%LocalAppData%` on Windows). Change that with
`--cache-dir` or `OCTOCOMPOSE_CACHE_DIR`. It can be deleted at any time.

## See Also

- [Pull, verify and upgrade](cli-reference/pull-verify-and-upgrade.md)
- [Chart Maintainers](chart-maintainers.md) - publish charts and manage keys
