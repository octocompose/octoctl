# FAQ

## Do I need a chart?

No. `octoctl up -d` works with any `compose.yaml`. You still get operator overlays,
`.age` secrets and image mirrors.

## Can I stop using octoctl?

Yes. `octoctl octo config show` prints the Compose file the engine gets. Save it,
provide the secret files yourself, and run the engine directly.

## Why does octoctl say several targets match?

The deployment has, for example, `default@docker` and `default@podman`. Pass
`-o docker`, or set `OCTOCOMPOSE_OPERATOR`. See
[How the target is chosen](operators-and-targets.md#how-the-target-is-chosen).

## Why does my flag not reach octoctl?

`octoctl` only reads `-t`, `-o`, `-P` and `--progress` **before** the command.
Everything after it belongs to the engine:

```bash
octoctl -t prod@incus up -d   # octoctl gets -t
octoctl up -d -t 5            # the engine gets -t
```

## Why does octo init ask only about some values?

It asks for what the chart requires or marks as worth asking. The rest is in your
`compose.yaml` as comments, with defaults. Press Enter to keep a suggestion, or
type `""` to clear it.

## Does `service_healthy` work on every engine?

Yes, as long as the service has a `healthcheck` in the Compose file. Do not rely
on the one in the image, because `podman-compose` ignores it. Chart authors find
more in [Healthchecks](chart-authoring.md#healthchecks).

## Why do I need an SSH key?

A chart deployment is a Git repository that lists in `signing/` which keys may
change it. Every commit has to be signed by one of them. `octo verify`, `octo pull`
and `octo upgrade` check that and refuse a commit from anyone else, even if they can
push to your repository. `up`, `down` and the other engine commands check only the
last commit, see
[What is verified, when](charts-and-trust.md#what-is-verified-when).

Only SSH keys work there, GPG keys do not. Most people already have an SSH key, and
verifying needs no key server. A separate key for signing is fine:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/id_signing
```

Without a chart you need no key.

## Do I have to add the key to GitHub, GitLab or Forgejo?

Not for `octoctl`, which only looks at `signing/`. Add the **public** key
(`~/.ssh/id_ed25519.pub`) if you want the forge to show your commits as verified:

| Forge         | Where                                                                                   |
| ------------- | --------------------------------------------------------------------------------------- |
| [GitHub][gh]  | Settings > SSH and GPG keys > New SSH key, key type **Signing Key**                     |
| [GitLab][gl]  | Edit profile > Access > SSH keys > Add new key, usage type **Authentication & Signing** |
| [Forgejo][fj] | Settings > SSH / GPG keys > add the key, then **Verify** and run the command it shows   |

- On GitHub, a key you use to log in does not count. Add it a second time as signing
  key. `octoctl octo trust add github:<user>` also finds signing keys only.
- The email in your commits has to belong to your account.

[gh]: https://docs.github.com/en/authentication/connecting-to-github-with-ssh/adding-a-new-ssh-key-to-your-github-account
[gl]: https://docs.gitlab.com/user/project/repository/signed_commits/ssh/
[fj]: https://docs.codeberg.org/security/ssh-key/

## A command refuses my deployment repository. Why?

`octo` commands verify the whole history of the deployment before they change
anything, and engine commands verify the last commit. One unsigned commit is enough
to fail:

```text
error: verifying deployment repository ...: commit 2b7e568b...: commit is not SSH-signed
```

If it is the last commit, sign it again. Then turn on signing for the repository:

```bash
git commit --amend --no-edit -S
git config commit.gpgsign true
```

`octoctl octo verify` checks the whole history again.
