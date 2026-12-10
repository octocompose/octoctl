# AGENTS.md

AI-specific and meta rules for working in this repository.

To get an idea about the project read [README.md](README.md), the redesign
notes at `../work/20261204-redesign/plan.md`, and the user docs in `../docs/`
(separate repository).

## Rule hierarchy

1. [CONTRIBUTING.md](CONTRIBUTING.md) - canonical coding, architecture, testing,
   and workflow rules; recursively read the docs it references.
2. This file - AI-specific rules, legal constraints, formatting, and
   architectural principles.
3. `AGENTS.local.md` - personal collaboration notes (untracked, local only).

Resolve conflicts upward: CONTRIBUTING.md beats this file, which beats local
notes. A lower layer may add guidance only where the higher layer is silent; it
may not weaken or contradict a higher layer.

Keep project policy in CONTRIBUTING.md. This file adds AI-specific execution
rules and repository-specific clarifications. Everything not fixed here is
discussable - always ask before guessing.

## Humans first

Any agent must optimize for humans. Tools are LLM-first but not LLM-only:
help text, error messages (including the suggested fix), and docs must stay
fully usable by a human without an LLM.

## Legal

Licensing is in [CONTRIBUTING.md](CONTRIBUTING.md). What is specific to you:

- Only human beings are allowed to sign the Developer Certificate of Ownership
  (DCO / Signed-off-by).
- Only human beings can ever be credited within commit messages.

## Formatting

- No non-ASCII characters in code and docs.
- Follow the comment rules in CONTRIBUTING.md. In addition to required exported
  doc comments, do not write organizational comments or comments that merely
  summarize the code; add comments for non-obvious reasons and constraints.
- Commit messages are kept as short and to the point as possible, no need to
  summarize the whole issue. Keep the conventional
  `<type>(<scope>): <description>` format from CONTRIBUTING.md.
- Prefer `just fix <path>` over ad-hoc diagnostic tools like raw `go vet` or
  `gci`.
- We don't use the define and test one line `if` syntax, instead splitting
  definition and testing across two lines:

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

## Architectural decisions

Seven rules. A1 is why the rest exist; most of them push in one direction: fewer
hops and plainer types.

### A1. Code is written once and read many times

Keep it simple, and follow the lead of whoever is directing the work - they sign
it, so their judgement decides. A helper is a hop: a frame the reader has to
hold on the way to the thing they came for. Inline helpers that only shorten one
caller or have one call site, unless the caller would stop being readable. The
same judgement applies to large functions: stop extracting when the code becomes
harder to follow.

### A2. Constraints outside, freedom inside

Preconditions belong at the boundary, and the body is then free to be direct.
Hops are the cost, not lines: a long function is fine, but a function defending
itself against its own callers is not. Checking again in the body re-decides
what the boundary already decided, and two places defining what is valid will
drift. It nests: an outer boundary constrains an inner one, and each body is
free inside what it was handed.

### A3. One struct, one domain

A type holding two unrelated concerns is a design error rather than an untidy
one; "too many fields" is how it shows up. Each field should have a clear domain
and ownership.

### A4. Sharing data is expensive

One owner per piece of data, and when it has to cross, the least of it that will
do. Every field that crosses is a field whose ownership and failure mode
somebody has to settle, and keep settled. A mutex, or a doc comment naming an
owner the code contradicts, is not an ownership boundary. Hand over a value that
says what changed - across goroutines, where this is sharpest, and between two
structs that both hold a copy.

### A5. A function does one job, including construction

Build clients at the caller or wiring boundary, where ownership and closing are
clear. Do not make a function return a client when its job is something else,
and avoid fields or lazy getters whose only purpose is deferred construction.

### A6. Abstractions are the author's call

An interface, a plugin seam, a layer - each is a bet on what will vary, and what
settles it is where the project is going, which is not in the tree. Adding one
is a decision for whoever is directing the work. Taking one away is welcome
where it is genuinely unearned, but "I cannot see what this is for" is not the
same finding as "this is for nothing", and the difference is one question.

### A7. A parameter carries no more than the body uses

Take the values the function reads, not the object they came from. `runCompose`
needs two writers, so it takes `stdout, stderr io.Writer` rather than the
`*cli.Command` they hang off - one parameter more, not fewer. Where the list is
long, name it: `startArgs` holds the flags `start` reads and nothing else. That
it is one struct is not the point - the caller fills it for this callee, where
`*cli.Command` carries the framework's whole world.

Forwarding the wide one is an invitation: the next change reaches for a flag off
the object the function was already handed, and a helper that execs a binary now
depends on the CLI framework.

## Testing

Follow [CONTRIBUTING.md](CONTRIBUTING.md). Test against real local artifacts
(temp dirs, CUE evaluation, `age` encryption, local Git repos with SSH
signatures) rather than inventing mocks.

## Working in this repo

- Check existing patterns in the codebase before creating new ones.
- This repository is `octoctl/`. The parent workspace (`..`) holds the sibling
  repositories (`charts/`, `docs/`, legacy `operator-*`) and `work/`; the
  redesign notes in `../work/20261204-redesign/` describe the target
  architecture. Shared conventions live in `../../incus-compose/`. Check
  `git status` here before assuming branch or working-tree state.
- Think through framework/library behavior (CUE unification, Compose Spec,
  `age`, `golang.org/x/crypto/ssh`) before coding.
- Keep code direct - no unnecessary intermediate variables.
- If cycling (same approach, no progress), stop and ask.
- Removing user-visible output or an exported symbol is its own announced
  change, never folded into a cleanup.
- Run long commands (test suites, builds, compose stacks) in the foreground;
  several agents may share one host, see `AGENTS.local.md`.
- Never chain edit -> test -> restore in one shell invocation. Interrupted or
  denied mid-chain the edit lands and the restore never runs; keep each step
  separately reversible.
- Never leak decrypted secrets into `config show`, `config diff`, logs, or
  persistent repo files.

## Navigation

**Navigate with `rg`.** Use `rg` to locate a symbol, list its call sites, or
sweep a package - and do not ask first.

Renaming a symbol is `sed` over `git ls-files '*.go'` with word boundaries, and
`golangci-lint run <path>` afterwards to catch what it missed.

### After every Go edit

Run `just fix <path>`. It reports a broken import as `typecheck`, so a package
that lints clean also compiles. Scope it to the edited package to keep feedback
fast and avoid cross-worktree cache interference.
