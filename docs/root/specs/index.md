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

Nothing here describes `octoctl` as shipped. For that, see
[Chart Maintainers](/chart-maintainers), [Charts and Trust](/charts-and-trust)
and the [CLI Reference](/cli-reference).

## The control-plane spec

> **Spec in development.** One design in three pages, ahead of the code that
> implements it.

**Invariants** (each changes only by a deliberate decision, with the reason
written down): the trust layer is non-composable and fails closed; one key
mechanism everywhere, no browser exception (the browser is never a principal;
the GUI is `octodesktop` over the same SSH door); exactly one token kind, signed
by exactly one issuer; servers and nodes are never maintainers, and the two
bootstrap allowances are stated at the push boundary; validity, authority and
canonicity are three separate questions and never conflated.

**Scope:** the spec is one design in three parts:

1. [The Ecosystem](/specs/ecosystem) - the OctoCompose ecosystem: its parts, the
   API, octohost as a daemon, and how the stack scales.
2. [SSH Authentication](/specs/ssh-authentication) - exclusively its SSH
   authentication: what it provides, and the edge cases that come with it.
3. [The Git Tree](/specs/git-tree) - the Git tree: multi-tier topology, settings
   delegation, scaling, and the age key tree.

**Already built, out of scope here:** incus-compose, octoctl, charts including
the SSH `signers/` chaining (implemented in octoctl, documented in the separate
[Charts and Trust](/charts-and-trust) note), and lazyincus. This spec designs
only the control-plane stack: octohost, octo-hostc, octocli, octodesktop,
octogit, and octoage. The API is HTTP-shaped over SSH; octocli remotes reach
sshd directly on 22 or through the wss byte pipe on 443 (per named-remote
config); the GUI is `octodesktop`, a desktop app on the user's machine that
reaches octohost only through the SSH front door. There is no server-side web
UI, no browser-terminal transport, and no browser path at all in the design.
