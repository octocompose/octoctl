# Secrets

`octoctl` decrypts [`age`](https://age-encryption.org/) files while rendering, so
you can commit secrets next to your `compose.yaml`. The Compose syntax stays the
same:

```yaml
services:
  db:
    image: docker.io/library/postgres:15
    environment:
      POSTGRES_PASSWORD_FILE: /run/secrets/db_password
    secrets: [db_password]

secrets:
  db_password:
    file: ./octocompose/secrets/db_password # finds db_password.age
```

| Key         | Also called | Where it lives                                       | Who may see it |
| ----------- | ----------- | ---------------------------------------------------- | -------------- |
| Public key  | Recipient   | `octocompose/recipients/`, committed                 | Everybody      |
| Private key | Identity    | `~/.config/octocompose/identities/`, on your machine | Only you       |

## Everyday use

```bash
# create a secret, or overwrite one
echo -n 'hunter2' | octoctl octo secrets edit --create db_password
echo -n 'hunter3' | octoctl octo secrets edit db_password

# change it in $VISUAL or $EDITOR
octoctl octo secrets edit db_password

# encrypt a plaintext file that is already there
octoctl octo secrets encrypt db_password

octoctl up -d
```

Each of these commits the files it wrote, signed. Your own edits, also those in
`recipients/`, stay uncommitted until you commit them.

`start` and `restart` reuse the last build. A new value arrives with the next
`up`, and until then the old plaintext stays under `builds/`.

`octo config show` and `octo config diff` never decrypt anything.

## How a file is found

`octoctl` looks for `<path>` and `<path>.age`. If both exist it stops, because it
cannot know which one is right.

### One value per target

A path under `octocompose/secrets/` is looked up in the target first:

1. `octocompose/targets/<name>@<operator>/secrets/db_password`
2. `octocompose/secrets/db_password`

```bash
echo -n 'other' | octoctl octo secrets edit --create -t prod@incus db_password
```

Other paths, such as `./secrets/db_password`, work but have no value per target.

Decrypted files go to `builds/<target>/<project>/secrets/` with mode `0600`.

## Environment variables instead of files

For an application that cannot read a file:

```yaml
services:
  app:
    environment:
      DB_PASSWORD: ${DB_PASSWORD}

secrets:
  db_password:
    environment: DB_PASSWORD
    x-octocompose:
      generate: "urlsafe:32"
```

`octoctl` decrypts `octocompose/secrets/db_password.age` and passes the value to
the engine as `DB_PASSWORD`. If your shell already sets the variable, your value
is used and a warning printed. Without `x-octocompose` the variable is left to
your shell.

Prefer files. Other processes of the same user can read an environment.

## Who can decrypt

Secrets are encrypted for all of these together:

- `octocompose/recipients/**/*.pub`
- `octocompose/targets/<target>/recipients/**/*.pub`, for the secrets of that
  target
- `age.recipients` in the configuration, and `OCTOCOMPOSE_AGE_RECIPIENTS`

Only if that gives no key, `~/.config/octocompose/recipients/` is used.

To let developers read `dev` but not `prod`:

```text
octocompose/
  recipients/ops/alice.pub                      # reads everything
  targets/dev@incus/recipients/dev/bob.pub      # reads the secrets of dev
```

### Add a person

Put their public key into `octocompose/recipients/`, then re-encrypt:

```bash
octoctl octo secrets rekey
```

### Remove a person

Delete their `.pub` file, run `rekey`, and then **change the secrets themselves**.
Whoever could decrypt them still can, from the Git history.

### rekey options

```bash
octoctl octo secrets rekey --dry-run                  # change nothing
octoctl octo secrets rekey --verify                   # check that you can still decrypt
octoctl octo secrets rekey -i ~/old.key               # also decrypt with an old key
octoctl octo secrets rekey -t dev@incus               # one target
octoctl octo secrets rekey --root-only                # not the targets
octoctl octo secrets rekey octocompose/secrets/db_password.age
```

If one file fails, none is changed.

## Keys

### Create one

```bash
octoctl octo secrets generate-identity laptop
```

This writes `identities/laptop.key` and `recipients/laptop.pub` under
`~/.config/octocompose/`. Inside a deployment it also adds the public key there
and commits it. Run `rekey` afterwards. Existing files are never overwritten.

**Back up the private key.** Without it nobody can recover the secrets.

### Where private keys are looked up

All of these are tried:

1. `OCTOCOMPOSE_AGE_KEY`, the key itself. Useful in CI.
2. `OCTOCOMPOSE_AGE_KEY_FILE`, a path
3. `age.identities` in the configuration
4. `~/.config/octocompose/identities/`
5. `~/.ssh/id_ed25519` and `~/.ssh/id_rsa`, unless they have a passphrase

### Do not mix key types

New keys are post-quantum (`age1pq1...`). Every other type counts as classic:
`age1...`, `ssh-ed25519`, `ssh-rsa` and all plugin keys, including the
post-quantum `age1tagpq1...`. A file is only as strong as its weakest key, so
`octoctl` refuses to encrypt for both kinds:

```text
error: recipients mix post-quantum and classic age keys (post-quantum: default.pub, classic: yubikey.pub)
```

If one person uses a hardware or SSH key, everybody needs a classic key:

```bash
octoctl octo secrets generate-identity --classic laptop
```

### Hardware keys

`octoctl` runs `age` plugins such as
[`age-plugin-yubikey`](https://github.com/str4d/age-plugin-yubikey), which must be
in `$PATH`. Keep the two halves apart:

```bash
age-plugin-yubikey --list > ~/.config/octocompose/recipients/yubikey.pub
age-plugin-yubikey --identity > ~/.config/octocompose/identities/yubikey.key
chmod 600 ~/.config/octocompose/identities/yubikey.key
```

- The plugin for a public key is named after it: `age1yubikey1...` runs
  `age-plugin-yubikey`, `age1tagpq1...` runs `age-plugin-tagpq`. Everybody who
  encrypts needs it.
- `AGE-PLUGIN-...` lines belong into `identities/`. In `recipients/` they are
  refused.

## Secrets from charts

A chart can generate a secret or ask for it during `octo init`. The result is an
ordinary `.age` file that you can edit like any other:

```cue
secrets: {
	app_secret: "x-octocompose": generate: "urlsafe:64"
	smtp_password: "x-octocompose": prompt: "SMTP password"
}
```

Formats are `urlsafe:<length>`, `password:<length>` and `hex:<length>`.

## Command details

**`secrets edit`**

- Any input that is not a terminal is the new value. One trailing newline is
  removed, and empty input is an error.
- Editors that return at once have to wait, for example `--editor "code --wait"`.
  Saving without a change writes nothing.
- `--create` refuses to replace a file, and without it a missing file is an error.
- With `-t`, only the file of that target is changed.
- `--verify` checks that you can decrypt the result, `--dry-run` writes nothing,
  `--json` prints the result for scripts.

**`secrets encrypt`**

- The plaintext is removed after the new file was decrypted successfully.
- The secret has to be listed under `secrets:` in the rendered Compose file.

Names are the keys under `secrets:`, without `.age`. Secrets with
`external: true` cannot be edited.

## See Also

- [Environment Variables](environment-variables.md)
- [Operators and Targets](operators-and-targets.md)
