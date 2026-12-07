# Building and running octoctl.

# Build the octoctl binary into dist/octoctl, stamped with VERSION.
build:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p dist
    go build -ldflags "-X main.version={{ VERSION }}" -o dist/octoctl ./cmd/octoctl

# Run octoctl from source with the same version stamp as `just build`.
[doc("Run octoctl from source: just run --help")]
run *args:
    @go run -ldflags "-X main.version={{ VERSION }}" ./cmd/octoctl {{ args }}
