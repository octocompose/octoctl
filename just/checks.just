# Lint, tidy, and pre-commit gates.

# Run golangci-lint on the given package path.
lint path="./...":
    golangci-lint run {{ path }}

# Run golangci-lint with auto-fixes on the given package path.
fix path="./...":
    golangci-lint run --fix {{ path }}

# Tidy go.mod and go.sum.
tidy:
    go mod tidy

# Check one-way package import boundaries.
boundary:
    #!/usr/bin/env bash
    set -uo pipefail
    mod="github.com/octocompose/octoctl"
    failed=()

    check() {
        local pkg="$1" pattern="$2" why="$3"
        local deps
        deps=$(go list -deps "$pkg" 2>/dev/null || true)
        if [ -z "$deps" ]; then
            echo "==> $pkg does not resolve"
            failed+=("$pkg")
            return
        fi
        local hits
        hits=$(echo "$deps" | grep -E "$pattern" || true)
        if [ -n "$hits" ]; then
            echo "==> $pkg must not import $why"
            echo "$hits" | sed 's/^/    /'
            failed+=("$pkg")
        fi
    }

    for pkg in ./internal/schema/... ./internal/config/... ./internal/secrets/... ./internal/shared/... ./internal/registry/... ./internal/trust/...; do
        check "$pkg" "^${mod}/(internal/(render|octo|operator|publish|initx|upgrade|verify)|cmd)(/|$)" "internal render, octo, operator, publish, initx, upgrade, verify, or cmd"
    done

    for pkg in ./internal/shared/... ./internal/registry/... ./internal/builds/...; do
        leaf=$(basename "${pkg%/...}")
        leaf_deps=$(go list -deps "$pkg" 2>/dev/null | grep "^${mod}/internal/" | grep -Ev "^${mod}/internal/(${leaf}|lock)(/|$)" || true)
        if [ -n "$leaf_deps" ]; then
            echo "==> $pkg must not import any internal package other than itself and lock"
            echo "$leaf_deps" | sed 's/^/    /'
            failed+=("$pkg")
        fi
    done

    check ./internal/render/... "^${mod}/(internal/(octo|operator|publish|initx|upgrade|verify)|cmd)(/|$)" "internal octo, operator, publish, initx, upgrade, verify, or cmd"
    check ./internal/octo/... "^${mod}/(internal/(operator|render|secrets|publish|initx|upgrade|verify)|cmd)(/|$)" "internal operator, render, secrets, publish, initx, upgrade, verify, or cmd"
    check ./internal/operator/... "^${mod}/(internal/(render|publish|initx|upgrade|verify)|cmd)(/|$)" "internal render, publish, initx, upgrade, verify, or cmd"

    for pkg in ./internal/publish/... ./internal/initx/... ./internal/upgrade/... ./internal/verify/...; do
        check "$pkg" "^${mod}/cmd(/|$)" "cmd"
    done

    if [ ${#failed[@]} -gt 0 ]; then
        echo "boundary violated in: ${failed[*]}" >&2
        exit 1
    fi

    echo "boundaries hold"

# Run all pre-commit checks: tidy, boundary, lint, and tests.
pre-commit:
    just tidy
    just boundary
    just lint
    just test
