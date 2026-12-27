# test/fixtures

One directory per scenario; the name is the description.

- `charts-repo/` - minimal charts monorepo with multiple semver tracks and
  sub-releases (`r1`, `r2`, `r3`, `r10`, prereleases) under `apps/demo/`
  (plain files; tests git-init and SSH-sign a copy at
  runtime via `testutil.SignedChartsRepo`, injecting the generated signer key
  into `signers/maint/key1.pub`). Never commit private keys here.
- `lifecycle-repo/` - charts monorepo whose `apps/serve` chart wants a working
  http server on every version: `v1.0.0/r1` boots `busybox httpd`, `v1.1.0/r1`
  boots bare `busybox`, and both declare the same `post-upgrade` `probe` step,
  so an upgrade to v1.1.0 lands and its phase fails. Signed at runtime via
  `testutil.SignedChartsRepo`.
- `upgrade-repo/` - charts monorepo whose `apps/migrate` chart mimics a
  major-version data migration with busybox markers: `v1.1.0/r1` declares a
  `pre-upgrade` step gated on `when: ["minor-upgrade"]` that writes
  `/old/minor-marker`, `v2.0.0/r1` declares one gated on
  `when: ["major-upgrade"]` that copies the old volume's markers into the new
  volume. Signed at runtime via `testutil.SignedChartsRepo`.
- `vendor-repo/` - vendor repo with unrelated files at the git root and the
  whole octo module under `octo/` (`cue.mod`, `v1.0.0/r1`, `v1.1.0/r1`);
  tests git-init and SSH-sign a copy at runtime via
  `testutil.SignedVendorRepo`, injecting the signer key into
  `octo/signers/maint/key1.pub`.
- `deployments/standalone` - plain compose.yaml, no x-octocompose.
- `deployments/standalone-overlay` - base compose.yaml plus a
  compose.podman.yaml engine overlay.
- `deployments/chart-backed` - compose.yaml pinned to charts-repo apps/demo.
