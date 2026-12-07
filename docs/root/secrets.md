---
date: "2026-12-07T23:25:00Z"
dateCreated: "2026-12-07T23:25:00Z"
description: Drop-in age-encrypted secrets with automatic .age detection, per-target overrides, in-repo recipients, and host-local identities.
editor: markdown
published: true
tags: []
title: Secrets
leafwiki_id: octoSecr1
leafwiki_title: Secrets
leafwiki_created_at: "2026-12-07T23:25:00Z"
leafwiki_updated_at: "2026-12-07T23:25:00Z"
leafwiki_creator_id: system
leafwiki_last_author_id: system
---

# Secrets

`octoctl` provides native [`age`](https://age-encryption.org/) decryption in Go
(`filippo.io/age`), letting you commit encrypted secrets alongside your
`compose.yaml` while keeping standard Compose `secrets:` definitions unchanged.

## Drop-in `.age` files and auto-detection

```yaml
secrets:
  db_password:
    file: ./secrets/db_password
```

When `octoctl` materializes secrets for a target `<name>@<operator>`:

1. **Per-target lookup first:** Relative paths under `secrets/` resolve in
   order:
   - `octocompose/targets/<name>@<operator>/secrets/<rel>`
   - root `secrets/<rel>`
   This lets `staging@incus` and `prod@incus` hold different secret values
   without modifying `compose.yaml`.
2. **Automatic `.age` detection:**
   - If `file:` ends in `.age`, `octoctl` decrypts it directly.
   - If `file:` has no `.age` suffix, `octoctl` checks both `<path>` and
     `<path>.age`. If only `<path>.age` exists, it decrypts it; if only
     `<path>` exists, it uses the plaintext file.
   - **Ambiguity guard:** If *both* `<path>` and `<path>.age` exist at the
     same time, `octoctl` fails loudly rather than guessing.
3. **Runtime output:** Decrypted files are written to
   `builds/<target>/<project>/secrets/<name>` with mode `0600`, and
   `secrets.<name>.file` in the rendered `compose.yaml` is rewritten to
   `./secrets/<name>`.

`octoctl octo config show` and `octoctl octo config diff` run in dry mode and
**never** decrypt or print secret values.

## Recipients (public keys, in-repo)

Recipients determine who can decrypt secrets encrypted by `octoctl octo init`.
Store one public key (`age1...`, `ssh-ed25519 ...`, or `ssh-rsa ...`) per
`.pub` file:

- **Global (all targets):** `octocompose/recipients/<name>/<key>.pub`
- **Per-target:** `octocompose/targets/<target>/recipients/<name>/<key>.pub`

A target secret is encrypted for the union of global + target recipients. For
example, placing operators in `octocompose/recipients/ops/*.pub` and
developers in `octocompose/targets/dev@incus/recipients/<dev>/*.pub` lets
developers and operators decrypt `dev`, while only operators can decrypt
`prod`.

Fallback recipient sources (when no repo recipients exist):

- `OCTOCOMPOSE_AGE_RECIPIENTS` environment variable
- `x-octocompose.octoctl.age.recipients` (deployment or global config)
- `~/.config/octocompose/recipients.age`

## Identities (private keys, host-local)

Private decryption keys are never committed to the repo. `octoctl` loads
identities in order:

1. `OCTOCOMPOSE_AGE_KEY` environment variable (raw `AGE-SECRET-KEY-...`, ideal
   for CI)
2. `OCTOCOMPOSE_AGE_KEY_FILE` environment variable (path to an identity file,
   hardware key stub, or SSH private key)
3. `x-octocompose.octoctl.age.identities` paths (deployment or
   `~/.config/octocompose/config.yaml`)
4. `~/.config/octocompose/identities.txt` (if present)
5. Standard SSH private keys (`~/.ssh/id_ed25519`, `~/.ssh/id_rsa`) via
   `filippo.io/age/agessh`

## Chart secret generators and prompts

Charts can declare secret generation or interactive prompts under
`secrets.<name>.x-octocompose`:

```cue
secrets: {
	penpot_secret_key: {
		file: *"./secrets/penpot_secret_key" | string
		"x-octocompose": generate: "urlsafe:64"
	}
	postgres_password: {
		file: *"./secrets/postgres_password" | string
		"x-octocompose": generate: "password:32"
	}
	smtp_password: {
		file: *"./secrets/smtp_password" | string
		"x-octocompose": prompt: "SMTP password"
	}
}
```

Supported `generate` formats: `urlsafe:<len>`, `password:<len>`, and
`hex:<len>`. During `octoctl octo init`, generated and prompted secrets are
encrypted directly into `secrets/<name>.age`.
