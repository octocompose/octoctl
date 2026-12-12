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
    file: ./octocompose/secrets/db_password
```

When `octoctl` materializes secrets for a target `<name>@<operator>`:

1. **Per-target lookup first:** Relative paths under `octocompose/secrets/`
   resolve in order:
   - `octocompose/targets/<name>@<operator>/secrets/<rel>`
   - root `octocompose/secrets/<rel>` This lets `staging@incus` and `prod@incus`
     hold different secret values without modifying `compose.yaml`.
2. **Automatic `.age` detection:**
   - If `file:` ends in `.age`, `octoctl` decrypts it directly.
   - If `file:` has no `.age` suffix, `octoctl` checks both `<path>` and
     `<path>.age`. If only `<path>.age` exists, it decrypts it; if only `<path>`
     exists, it uses the plaintext file.
   - **Ambiguity guard:** If _both_ `<path>` and `<path>.age` exist at the same
     time, `octoctl` fails loudly rather than guessing.
3. **Runtime output:** Decrypted files are written to
   `builds/<target>/<project>/secrets/<name>` with mode `0600`, and
   `secrets.<name>.file` in the rendered `compose.yaml` is rewritten to
   `./secrets/<name>`.

`octoctl octo config show` and `octoctl octo config diff` run in dry mode and
**never** decrypt or print secret values.

## Environment secrets (`environment:`)

For apps that cannot read a secret file, a managed secret can be injected as an
environment variable instead:

```yaml
secrets:
  db_password:
    environment: "DB_PASSWORD"
    x-octocompose:
      generate: "urlsafe:32"
```

At deploy time (`up`, `down`, `exec`, ...), `octoctl` decrypts
`octocompose/secrets/db_password.age` (same per-target lookup rules as `file:`)
and passes `DB_PASSWORD` in the operator process environment, so
`${DB_PASSWORD}` interpolation in the rendered `compose.yaml` resolves inside
the operator. The plaintext never lands in
`builds/<target>/<project>/compose.yaml`. If the variable is already set in your
shell, `octoctl` keeps your value and prints a warning.

Caveat: environment variables are visible via `/proc/<pid>/environ` to the same
user and to root. Prefer `file:` secrets with a `*_FILE` variable where the app
supports it. `external: true` and unmanaged `environment:` secrets (those
without `x-octocompose`) are left to your shell.

## Recipients (public keys, in-repo)

Recipients determine who can decrypt secrets encrypted by `octoctl octo init`.
Store one public key (`age1...`, `age1pq1...`, plugin recipients such as
`age1yubikey1...`, `ssh-ed25519 ...`, or `ssh-rsa ...`) per `.pub` file
(full-line and inline `#` comments are ignored):

- **Global (all targets):** `octocompose/recipients/<name>/<key>.pub`
- **Per-target:** `octocompose/targets/<target>/recipients/<name>/<key>.pub`

A target secret is encrypted for the union of global + target recipients. For
example, placing operators in `octocompose/recipients/ops/*.pub` and developers
in `octocompose/targets/dev@incus/recipients/<dev>/*.pub` lets developers and
operators decrypt `dev`, while only operators can decrypt `prod`.

Fallback recipient sources (when no repo recipients exist):

- `OCTOCOMPOSE_AGE_RECIPIENTS` environment variable
- `x-octocompose.octoctl.age.recipients` (deployment or global config)
- `~/.config/octocompose/recipients/` (one `.pub` file per key, e.g.
  `default.pub`)

If no recipients are found during `octoctl octo init`, `octoctl` offers to
generate a new post-quantum `age` keypair in
`~/.config/octocompose/identities/default.key` (`0600`) and
`~/.config/octocompose/recipients/default.pub` automatically.

## Identities (private keys, host-local)

Private decryption keys are never committed to the repo. `octoctl` loads
identities in order:

1. `OCTOCOMPOSE_AGE_KEY` environment variable (raw `AGE-SECRET-KEY-...`, ideal
   for CI)
2. `OCTOCOMPOSE_AGE_KEY_FILE` environment variable (path to an identity file,
   hardware key stub, or SSH private key)
3. `x-octocompose.octoctl.age.identities` paths (deployment or
   `~/.config/octocompose/config.yaml`)
4. `~/.config/octocompose/identities/` (loaded recursively if present, skipping
   hidden files and `.pub` files; e.g. `default.key`)
5. Standard SSH private keys (`~/.ssh/id_ed25519`, `~/.ssh/id_rsa`) via
   `filippo.io/age/agessh`

Generate a new identity (and its public recipient) with:

```bash
octoctl octo secrets generate-identity           # prompts (default: default)
octoctl octo secrets generate-identity laptop
```

This is the same generation `octoctl octo init` offers when it finds no
recipients: a post-quantum `age` keypair in
`~/.config/octocompose/identities/<name>.key` (`0600`) with its public key in
`~/.config/octocompose/recipients/<name>.pub` (`0644`). An existing identity is
never overwritten.

Pass `--classic` to generate a legacy X25519 identity instead - for deployments
whose recipients stay classic, such as YubiKey hardware keys (PIV and FIDO2 have
no post-quantum operation). Generation refuses when either file of the pair
already exists, so a leftover `.pub` without its identity never collects a
second key line.

When the working directory (or `-P <dir>`) is a deployment, the public key is
also pinned to `octocompose/recipients/<name>.pub` in that deployment, so its
secrets are encrypted for the new identity; run `octoctl octo secrets rekey`
afterwards to re-encrypt existing secrets.

## Hardware keys (`age-plugin-yubikey`)

`octoctl` supports `age` hardware plugins such as
[`age-plugin-yubikey`](https://github.com/str4d/age-plugin-yubikey) natively via
`filippo.io/age/plugin` (the plugin binary must be on `$PATH`).

Keep the **public recipient** and the **identity stub** in their separate
directories:

```bash
# 1. Save the public recipient (age1yubikey1...) for offline encryption:
age-plugin-yubikey --list > ~/.config/octocompose/recipients/yubikey.pub

# 2. Save the identity stub (AGE-PLUGIN-YUBIKEY-...) for decryption:
age-plugin-yubikey --identity > ~/.config/octocompose/identities/yubikey.key
chmod 600 ~/.config/octocompose/identities/yubikey.key
```

- **Always use `age1yubikey1...` in `recipients/`** (either
  `~/.config/octocompose/recipients/` or `octocompose/recipients/`). It encrypts
  completely offline without needing the YubiKey plugged in.
- **Do not put `AGE-PLUGIN-YUBIKEY-...` identity stubs in `recipients/`:**
  encrypting through an identity stub requires `age-plugin-yubikey` to open the
  physical YubiKey at encryption time and will prompt for it if unplugged.
- Put `AGE-PLUGIN-YUBIKEY-...` only in `~/.config/octocompose/identities/`,
  where it is used solely during decryption (`octoctl up`).

## Editing secrets

`octoctl octo secrets edit <name>` sets one secret in place. Everything on disk
stays `.age`, stays inside the deployment, and plaintext never reaches stdout,
logs, or disk outside a `0600` editor temp file:

```bash
echo -n 'hunter2' | octoctl octo secrets edit db_password   # pipe overwrites
octoctl octo secrets edit db_password                     # terminal -> $VISUAL/$EDITOR
printf 'tok' | octoctl octo secrets edit --create extra     # new secret
```

- **Pipe mode:** any non-terminal stdin (including `/dev/null`) is read as the
  value. Exactly one trailing newline (and a `\r` before it) is stripped, so
  `echo 'x'` and `printf 'x'` write the same value; `"x\n\n"` keeps one newline.
  Empty input is an error and never opens an editor.
- **Editor mode:** a terminal opens `$VISUAL`, `$EDITOR`, or `--editor` on the
  decrypted current value (an unreadable or corrupt file warns and opens an
  empty buffer, so a damaged secret is repairable). Saving the buffer unchanged
  reports `unchanged` and writes nothing. Editors that fork must wait, e.g.
  `code --wait`; a forked editor reads as unchanged.
- **Addressing:** the rendered top-level `secrets.<name>` decides where the
  value lands - a `file:` secret edits that path (repo-relative), a managed
  `environment:` secret (with `x-octocompose`) edits
  `octocompose/secrets/<name>`, while unmanaged `environment:`,
  `external: true`, and source-less entries are refused. An explicit
  `-t <target>` scopes the edit to `octocompose/targets/<target>/secrets/<name>`
  only - it never edits or shadows the root file.
- **`.age` only:** a secret that resolves to a plaintext file is refused;
  octoctl manages `.age`. Names are Compose secret keys (`[A-Za-z0-9._-]+`, no
  leading dot, no `.age` suffix); anything else errors.
- **`--create`:** writes `.age` at the addressed path
  (`octocompose/secrets/<name>.age` for undeclared names) and refuses with an
  error when a file already exists there, so it neither shadows nor clobbers.
  Without `--create`, a missing file is an error naming the path.
- **`--verify`** decrypts the fresh ciphertext with the base identities only
  (excluding `-i` extras) before writing; **`--dry-run`** encrypts in memory and
  changes nothing; **`--json`** emits a structured result in every state,
  including `unchanged` and dry-run.

After editing, `up`/`render` pick the new value up; `start`/`restart` reuse the
cached build, so the previous plaintext copy survives under
`builds/<target>/<project>/secrets/` until the next render.

To migrate an existing plaintext secret file to `.age` in place, use
`octoctl octo secrets encrypt <name>`. The value is preserved as-is - no pipe or
editor needed. The plaintext is removed only after the fresh `.age` ciphertext
verifies against your current identities, so a failed run leaves the plaintext
untouched (and never leaves both files behind silently: if both exist, the next
render fails with the ambiguity guard). Already-encrypted, undeclared, external,
unmanaged-`environment:`, and source-less names are refused; `-t <target>`
scopes the migration to the target's file only.

## Rotating keys and re-encrypting secrets

When you add or revoke a recipient key, rotate identities, or migrate to
post-quantum `age` / hardware keys, re-encrypt existing `.age` files in place
with `octoctl octo secrets rekey`:

```bash
# Preview what would be re-encrypted (decrypts and re-encrypts in memory only):
octoctl octo secrets rekey --dry-run

# Rotate from an old key to new configured identities and verify round-trip:
octoctl octo secrets rekey --verify --identity ~/.config/octocompose/identities/old.key

# Scope to one target or root secrets only:
octoctl octo secrets rekey --target dev@incus
octoctl octo secrets rekey --root-only
octoctl octo secrets rekey octocompose/secrets/db_password.age
```

- **Per-scope isolation:** Root `octocompose/secrets/**/*.age` files are
  re-encrypted for global recipients only, while
  `octocompose/targets/<target>/secrets/**/*.age` files are re-encrypted for
  global + that target's recipients.
- **All-or-nothing recipient kinds:** One `age` file holds either an
  all-post-quantum (`age1pq1...`) or an all-classic (`age1...`, `ssh-...`,
  `age1yubikey1...`) recipient set - mixing is refused, because the file would
  only be as strong as the classic recipient. Hardware recipients such as
  YubiKeys are classic (PIV has no post-quantum operation), so rotate or remove
  them before pinning a post-quantum recipient into the deployment.
- **All-or-nothing preflight:** Every secret in scope is decrypted and
  re-encrypted in memory before any file on disk is atomically replaced
  (`0600`). If any file fails to decrypt or verify, zero files are modified.
- **`--verify`:** Decrypts each newly encrypted ciphertext in memory using your
  current configured identities (excluding `--identity` rotation keys when base
  identities are present) to catch accidental lockouts before writing.

## Chart secret generators and prompts

Charts can declare secret generation or interactive prompts under
`secrets.<name>.x-octocompose`:

```cue
secrets: {
	penpot_secret_key: {
		file: *"./octocompose/secrets/penpot_secret_key" | string
		"x-octocompose": generate: "urlsafe:64"
	}
	postgres_password: {
		file: *"./octocompose/secrets/postgres_password" | string
		"x-octocompose": generate: "password:32"
	}
	smtp_password: {
		file: *"./octocompose/secrets/smtp_password" | string
		"x-octocompose": prompt: "SMTP password"
	}
}
```

Supported `generate` formats: `urlsafe:<len>`, `password:<len>`, and
`hex:<len>`. During `octoctl octo init`, generated and prompted secrets are
encrypted directly into `octocompose/secrets/<name>.age`.

In multi-chart deployments, secret names come from each chart's own `secrets:`
block and must be prefixed (via `values.prefix`) like every other top-level
name, because a secret defined by two chart instances is a render error.
