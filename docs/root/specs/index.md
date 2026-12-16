---
date: "2026-12-14T17:34:00Z"
dateCreated: "2026-12-14T17:34:00Z"
description: Specs in development - designs that fix the invariants of a future part of the stack, ahead of the code that implements them.
editor: markdown
published: true
tags: []
title: Specs
leafwiki_id: octoSpec0
leafwiki_title: Specs
leafwiki_created_at: "2026-12-14T17:34:00Z"
leafwiki_updated_at: "2026-12-14T17:34:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Specs

Design documents for parts of OctoCompose that do not exist yet. Each one fixes
the invariants of its part and the reasoning behind them, ahead of the code that
implements them: treat the invariants as binding and the rest - command names,
storage layouts, wire routes - as a working draft that the code settles.

At its core this spec is about **SSH-integrity-checked Git repositories in a
tree** - tier repos for the services, and SSH-integrity-checked deployment
repos for the workloads - **with age-encrypted secrets and the boundaries
around them** (who may read what, who may commit what, where trust anchors).

Nothing here describes `octoctl` as shipped. For that, see
[Chart Maintainers](/chart-maintainers), [Charts and Trust](/charts-and-trust)
and the [CLI Reference](/cli-reference).

## The control-plane spec

> **Spec in development.** One design in three pages, ahead of the code that
> implements it.

**Invariants** (each changes only by a deliberate decision, with the reason
written down): the trust layer is non-composable and fails closed; one key
mechanism everywhere (the browser is never a principal; the one carve-out is a
hosted _deployment_ UI that can only draft changes, never commit -
[&sect;3](/specs/ecosystem));
exactly one token kind, signed
by exactly one issuer; servers and nodes are never maintainers; repositories are
only ever created client-side, and the single bootstrap allowance (genesis
commit 0) is stated at the push boundary; **authentication,
authorization, and integrity are three separate questions and never conflated**
- authentication proves *who* (an SSH signature at the front door for
operators, a pinned `signers-hash` chain hop for services), authorization
decides *what* (scopes for operators, roles for services), integrity guarantees
*un-tampered data* (SSH signatures, the octogit chain walk); validity, authority
and canonicity are three further separate questions and never conflated. See
[Terms](/specs/terms) for the full glossary.

**Scope:** the spec is one design in three parts:

1. [The Ecosystem](/specs/ecosystem) - the OctoCompose ecosystem: its parts, the
   API, octohost as a daemon, and how the stack scales.
2. [SSH Authentication](/specs/ssh-authentication) - exclusively its SSH
   authentication: what it provides, and the edge cases that come with it.
3. [The Git Tree](/specs/git-tree) - the Git tree: multi-tier topology, settings
   delegation, scaling, and the age key tree.

Shared vocabulary for all three parts lives in [Terms](/specs/terms).

**Already built, out of scope here:** incus-compose, octoctl, charts including
the SSH `signers/` chaining (implemented in octoctl, documented in the separate
[Charts and Trust](/charts-and-trust) note), and lazyincus. This spec designs
only the control-plane stack: octohost, octo-hostc, octocli, octogit, and
octoage. The API is HTTP-shaped over SSH; octocli remotes reach sshd directly
on 22 (per named-remote config). There is no browser path for authentication;
the only hosted UI is the deployment authoring UI described in
[The Ecosystem](/specs/ecosystem) &sect;3, which cannot commit and holds no
keys.
