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

## A command refuses my deployment repository. Why?

`octoctl` verifies the whole history of the deployment before it changes
anything. One unsigned commit is enough to fail:

```text
error: verifying deployment repository ...: commit 2b7e568b...: commit is not SSH-signed
```

If it is the last commit, sign it again. Then turn on signing for the repository:

```bash
git commit --amend --no-edit -S
git config commit.gpgsign true
```
