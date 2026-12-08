# test/fixtures

One directory per scenario; the name is the description.

- `charts-repo/` - minimal charts monorepo with multiple semver tracks and
  sub-releases (`r1`, `r2`, `r3`, `r10`, prereleases) under `apps/demo/`
  (plain files; tests git-init and SSH-sign a copy at
  runtime via `testutil.SignedChartsRepo`, injecting the generated signer key
  into `signers/maint/key1.pub`). Never commit private keys here.
- `vendor-repo/` - vendor repo with unrelated files at the git root and the
  whole octo module under `octo/` (`cue.mod`, `v1.0.0/r1`, `v1.1.0/r1`);
  tests git-init and SSH-sign a copy at runtime via
  `testutil.SignedVendorRepo`, injecting the signer key into
  `octo/signers/maint/key1.pub`.
- `deployments/standalone` - plain compose.yaml, no x-octocompose.
- `deployments/standalone-overlay` - base compose.yaml plus a
  compose.podman.yaml engine overlay.
- `deployments/chart-backed` - compose.yaml pinned to charts-repo apps/demo.
