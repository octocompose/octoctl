# test/fixtures

One directory per scenario; the name is the description.

- `charts-repo/` - minimal charts monorepo with multiple semver tracks and
  sub-releases (`r1`, `r2`, `r3`, `r10`, prereleases) under `apps/demo/` and
  `packages/postgres/` (plain files; tests git-init and SSH-sign a copy at
  runtime via `testutil.SignedChartsRepo`, injecting the generated signer key
  into `signers/maint/key1.pub`). Never commit private keys here.
- `deployments/standalone` - plain compose.yaml, no x-octocompose.
- `deployments/standalone-overlay` - base compose.yaml plus a
  compose.podman.yaml engine overlay.
- `deployments/chart-backed` - compose.yaml pinned to charts-repo apps/demo.
