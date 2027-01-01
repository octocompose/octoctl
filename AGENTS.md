# AGENTS.md

AI-specific and meta rules for working in this repository.

To get an idea about the project read [README.md](README.md)
and the user docs in `docs/`.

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

## Architectural decisions

Read [Code design](CONTRIBUTING.md#code-design) in CONTRIBUTING.md, rules A1 to
A8, before writing or reviewing code. What is specific to you:

- Follow the lead of whoever is directing the work - they sign it, so their
  judgement decides.
- Ask before adding or removing an abstraction (A6). "I cannot see what this is
  for" is a question, not a finding.

## Testing

Follow [CONTRIBUTING.md](CONTRIBUTING.md). Test against real local artifacts
(temp dirs, CUE evaluation, `age` encryption, local Git repos with SSH
signatures) rather than inventing mocks.

## Working in this repo

- Check existing patterns in the codebase before creating new ones.
- This repository is `octoctl/` and carries the user docs in `docs/`. The parent
  workspace (`..`) holds the sibling repositories (`charts/`, legacy
  `operator-*`) and `work/`; the redesign notes in
  `../work/20261204-redesign/` describe the target architecture. Shared
  conventions live in `../../incus-compose/`. Check `git status` here before
  assuming branch or working-tree state.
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
