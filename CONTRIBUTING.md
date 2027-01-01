# Contributing to OctoCompose

Thank you for your interest in contributing! This document outlines the
conventions and practices we follow.

- **License**: Apache 2.0, no copyright assignment. Contributions cannot include
  code licensed under the GPL, AGPL, or LGPL.
- **DCO**: Every commit that lands carries a `Signed-off-by` line
  (`git commit -s`), and only a human may sign it. Work done in a maintainer's
  worktree is committed without any trailer; the maintainer signs it on the
  rebase.
- **AI tooling**: Contributors must fully own their work. AI tools cannot be
  credited. See also [AGENTS.md](AGENTS.md).

## Philosophy

**KISS** is about the solution: solve the problem in front of you, at the size
it actually has. Not the general case, not the one you expect next quarter. A
shallow package structure, direct code, working software over perfect
architecture.

**Boring** is about the reader: the next person should be able to guess how it
works before reading it. A plain loop over a clever pipeline, the standard
library over a dependency, the obvious name over the precise one, the pattern
already used three times in this repo over a better one used zero times. Code is
read far more often than it is written, and "boring" is what makes a diff cheap
to review at 23:00.

Neither is an excuse for a broken design. When they collide with correctness,
correctness wins - but say so, rather than quietly building the clever thing.

- No non-ASCII characters in code and docs

## Working with Go code

Follow the [Go proverbs](https://go-proverbs.github.io/).

## Architecture and design rules

Read the design docs before making architectural changes:

- `docs/` - user-facing documentation site (leafwiki sources in this repository)
- `../work/20261204-redesign/plan.md` - current redesign decisions superseding
  the original pre-redesign concept in `docs/`

Core boundaries:

- **Compose runtimes only**: OctoCompose targets Docker, Podman, and
  `incus-compose`. Do not add Kubernetes or baremetal orchestration.
- **Compose Spec compatibility**: Keep generated Compose output valid and place
  OctoCompose extensions under `x-octocompose`.
- **CUE charts, YAML user configs**: Charts are authored in CUE (`cue.mod/`);
  end users write standard Compose files (`compose.yaml`, `docker-compose.yaml`,
  or `compose.cue`) with optional `<stem>.<operator>.<ext>` overlays.
- **Batteries included**: All Compose operators (`incus`, `podman`, `docker`)
  and common validation/health tools are compiled into `octoctl`;
  external tool plugins use `$PATH` or OCI images.
- **Secrets and trust**: Use `age` for Git-friendly encrypted secrets (`.age`
  auto-detection) with optional Vault precedence, and Git + SSH signatures with
  a `signing/` key store (`signing/<role>/<uuid>/<version>/key.pub`) per chart
  repository and per deployment repository. Deployments are git repositories
  from day 0: every mutation is a signed commit and pull/upgrade verify the
  deployment chain. Git operations come from the shared `octo/git` module,
  forge APIs from `octo/forge`.

Contributions that violate these boundaries will be rejected, regardless of
feature completeness or test coverage.

### Code design

Eight rules. A1 is why the rest exist; most of them push in one direction: fewer
hops and plainer types.

#### A1. Code is written once and read many times

Keep it simple. Every helper is a jump, and every jump is a frame the reader has
to hold on the way to the thing they came for. Extract only what the reader
never has to open: if understanding the caller means going into the helper,
inline it. A function with one caller almost never passes that test, unless the
caller would stop being readable without it. The same judgement applies to large
functions: stop extracting when the code becomes harder to follow. Where it
comes down to judgement, the maintainers decide.

#### A2. Constraints outside, freedom inside

Preconditions belong at the boundary, and the body is then free to be direct.
Hops are the cost, not lines: a long function is fine, but a function defending
itself against its own callers is not. Checking again in the body re-decides
what the boundary already decided, and two places defining what is valid will
drift. It nests: an outer boundary constrains an inner one, and each body is
free inside what it was handed.

#### A3. One struct, one domain

A type holding two unrelated concerns is a design error rather than an untidy
one; "too many fields" is how it shows up. Each field should have a clear domain
and ownership.

#### A4. Sharing data is expensive

One owner per piece of data, and when it has to cross, the least of it that will
do. Every field that crosses is a field whose ownership and failure mode
somebody has to settle, and keep settled. A mutex, or a doc comment naming an
owner the code contradicts, is not an ownership boundary. Hand over a value that
says what changed - across goroutines, where this is sharpest, and between two
structs that both hold a copy.

#### A5. A function does one job, including construction

Build clients at the caller or wiring boundary, where ownership and closing are
clear. Do not make a function return a client when its job is something else,
and avoid fields or lazy getters whose only purpose is deferred construction.

#### A6. Abstractions are the author's call

An interface, a plugin seam, a layer - each is a bet on what will vary, and what
settles it is where the project is going, which is not in the tree. Adding one
is a decision for the maintainers. Taking one away is welcome where it is
genuinely unearned, but "I cannot see what this is for" is not the same finding
as "this is for nothing", and the difference is one question.

#### A7. A parameter carries no more than the body uses

Take the values the function reads, not the object they came from. `editSecret`
reads a stream and writes two, so it takes `in io.Reader, out, errOut io.Writer`
rather than the `*octo.Engine` they hang off - more parameters, not fewer. Where
the list is long, name it: `editArgs` holds what `editSecret` reads and nothing
else. That it is one struct is not the point - the caller fills it for this
callee, where `*cli.Command` carries the framework's whole world.

Forwarding the wide one is an invitation: the next change reaches for a flag off
the object the function was already handed, and a helper that encrypts a file now
depends on the CLI framework.

#### A8. Prefer free functions over methods

Write a function that takes values and returns values before reaching for a type
with methods. A struct assembled through setters and `Start`/`Stop` is several
calls into one object, each a moment where it is half set up, and it leaves open
who closes the channel and whether it may start twice:

```go
// Avoid
func (c *HealthChecker) SetDeployment(d Deployment)
func (c *HealthChecker) SetOutput(ch chan<- healthResult)
func (c *HealthChecker) Start() error
func (c *HealthChecker) Stop()

// Prefer
func checkHealth(ctx context.Context, logger *slog.Logger, client *http.Client, d Deployment) error
```

You call it and you cancel its context; starting again is another call. With no
mutable state shared, a goroutine can run it without coordinating with anyone.

Structs carry data: arguments, results, and state. State that outlives a call
travels as a plain state struct, owned by one caller and passed to the functions
that work on it. Methods earn their place when an interface asks for them.
`editSecret` in `cmd/octoctl/secrets_edit.go` is the model.

## Project Structure

This repository is the `octoctl` Go module and holds the user documentation in
`docs/`.

```
octoctl/
  cmd/octoctl/          # CLI entry point, flag parsing, command wiring only
  internal/
    shared/             # Chart-repo and deployment layout: refs, versions, pins, paths, repo rewrites, deployment repo verify/commit (leaf)
    builds/             # Rendered build dir layout: staging, swap, crash recovery (leaf)
    schema/             # Embedded schema/v1 (Compose Spec + x-octocompose)
    config/             # Compose file discovery, YAML merge, registry/image rewriting
    secrets/            # .age resolution, decryption, recipients, generation
    render/             # CUE unification, path normalization, secret materialization, chart validation
    octo/               # Engine, target/operator resolution, exec, target vars (render step injected by cmd)
    operator/           # Operator interface + incus/podman/docker drivers
    publish/            # Chart push/merge/version/revoke pipelines: validation, immutability, signed commits, PRs
    initx/              # Init flows: deployment init, targets, chart/repo scaffolding, value prompts
    upgrade/            # Stepped chart upgrades with preflight rendering and rollback
    verify/             # Pinned and standalone chart verification, local module vetting, source pulling
    trust/              # Deployment signer store: add/remove/list signing/ keys, ResolveSigningPublicKey
    testutil/           # Shared test helpers (fixtures, local git repos)
```

Git operations (clone, fetch, push, diff, signed commits, key store,
verification) live in the shared `github.com/octocompose/octo/git` module;
forge APIs (detection, tokens, PRs, GitHub key import) in
`github.com/octocompose/octo/forge`. octoctl has no direct go-git imports.

**Package Guidelines**:

- `cmd/octoctl/` - CLI flag parsing, command handlers, wiring only
- Keep the package layout flat and shallow; direct, domain-scoped packages
- Root package - No Go code at root level (all in packages)
- Import direction is one-way: `cmd/octoctl` -> `{internal/publish,
internal/initx, internal/upgrade, internal/verify, internal/operator}` ->
  `internal/operator/<name>` -> `internal/octo` -> `internal/render` ->
  `{internal/builds, internal/config, internal/secrets, internal/schema,
internal/trust}` -> `internal/shared` (`just boundary` enforces
  it). `internal/shared` also imports `octo/git` for tree reads;

**Don't create**: deep nesting like `pkg/application/container/`, or abstraction
layers "for future flexibility".

## Build and Test Commands

Development dependencies (`go`, `golangci-lint`, `gotestsum`, `just`) are
provided by `flake.nix`. Use the `justfile` recipes:

```bash
just build            # Build dist/octoctl
just run -- --help    # Run from source
just test             # Tests with race detector + coverage report
just test-e2e         # Also remote end-to-end tests (needs a real engine)
just test-log         # Plain text of the newest test run's log
just lint             # golangci-lint run ./...
just fix <path>       # golangci-lint run --fix <path>
just boundary         # Check one-way package import boundaries
just pre-commit       # tidy + boundary + lint + test
```

## Code Style

### Naming

Prefer Go-style concise names over Java-style verbose names:

| Prefer     | Avoid                 |
| ---------- | --------------------- |
| `Copied()` | `IsCopiedToProject()` |
| `Status()` | `GetCurrentStatus()`  |
| `Valid()`  | `IsValidConfig()`     |
| `Loader`   | `ConfigLoadManager`   |
| `mu`       | `wellKnownMu`         |
| `err`      | `errorResult`         |

Go code reads better when names are short and context provides meaning.

Name a type for what it _is_, not for the role it plays: `Loader`, not
`ConfigLoadManager`. `-Manager`, `-Handler`, `-Service`, and `-Helper` suffixes
carry no information.

Don't qualify a variable with what it guards or holds when the scope already
says it - a mutex in a struct with one lock is `mu`.

### If statements

Do not define and test in a one-line `if`; split it across two lines:

```go
// Avoid
if err := op(); err != nil {
    return err
}

// Prefer
err := op()
if err != nil {
    return err
}
```

### Comments

- Every exported function and type gets a doc comment: **one line**, ending with
  a period.
- A second line needs a damn good reason - a trap the caller cannot infer from
  the signature. Anything longer belongs in `docs/`, the issue, or the commit
  message.
- Delete comments that restate the code. A self-explanatory line gets no comment
  at all; that is the common case, not the exception.
- Never explain previous behaviour. That is what `git log` is for.
- Comments are not safeguards. An API is concurrency-safe because it is
  mutex-free or confined to one goroutine, never because a comment says so.

### Use of `any`

Avoid using `any` (`interface{}`). Prefer a small, explicit interface. Use
generics only if they clearly reduce duplication.

### Unused parameters

Use `_` for unused parameters rather than ignoring in the function body:

```go
// Preferred
func (t *logTerminal) Read(_ []byte) (int, error) {

// Avoid
func (t *logTerminal) Read(p []byte) (int, error) {
    _ = p
```

### CLI environment variables

- Use `OCTOCOMPOSE_*` prefix for configuration env vars
- Support common standards like [no-color.org](https://no-color.org/) where
  applicable

### Error Handling

**Return errors, don't panic**:

```go
if err != nil {
    return fmt.Errorf("loading chart %s: %w", name, err)
}
```

**Aggregate errors for batch operations**:

```go
var errs error
for _, item := range items {
    err := operation(item)
    if err != nil {
        errs = errors.Join(errs, err)
    }
}
return errs
```

**Use sentinel errors**:

```go
var (
    ErrUntrustedSigner = errors.New("untrusted chart signer")
    ErrAmbiguousSecret = errors.New("both plaintext and encrypted secret exist")
)
```

**Check errors with errors.Is(), not string contains**:

```go
// Bad
if strings.Contains(err.Error(), "not found") { }

// Good
if errors.Is(err, ErrNotFound) { }
```

### Commit Messages

Use conventional commit format with package scope:

```
<type>(<package>): <description>
```

**Types**:

- `fix` - Bug fix
- `feat` - New feature or improvement
- `chore` - API, CLI, or build change

**Examples**:

```
fix(config): reject ambiguous plaintext and age secret files
feat(cmd): add --chart and --charts flags to init command
chore(operator): fold docker compose driver into octoctl
```

### Changelog

When a `CHANGELOG.md` is present, follow
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Add the entry in the
same commit as the change, under the unreleased heading, in
`Added`/`Changed`/`Fixed`, ending with `(by @handle)`.

An entry is needed when a user can observe the difference:

- behaviour, CLI flags, or command output
- a bug they could have hit, even when the cause was internal

No entry for contributor docs (`AGENTS.md`, `CONTRIBUTING.md`), the `docs/`
site, dev tooling (`Makefile`, `justfile`, `scripts/`), tests, refactors with
no observable difference, or a change to an exported symbol that no CLI user
can see.

Write what changed for the reader, not what you did to the code - "`octoctl
init` now verifies SSH-signed chart tags before prompting", not "added
verifyTag helper".

## Testing

- Use `github.com/stretchr/testify` (`require` / `assert`) for assertions.
- Always test edge cases, failure paths, and error conditions (`require.ErrorIs`
  where applicable).
- **Do not add mocks** where real local components work. Use real temporary
  directories, real CUE evaluation, real `age` keys, and real local Git repos
  with SSH signatures. Any mock is a maintainer's call - ask first.

## Compose Compatibility

Generated Compose output should be valid against the Compose Specification and
match target compose engines (`docker compose`, `podman compose`,
`incus-compose`) where possible.

- Keep OctoCompose-specific metadata under `x-octocompose`.
- Preserve engine-specific extensions (such as `x-incus`) when rendering for
  that operator.

## Questions?

- Open an issue for bugs or feature requests
- Check existing documentation in `docs/`
