# octoctl development commands
#
# Quick start:
#   just build          # Build dist/octoctl
#   just run <args>     # Run octoctl from source
#   just incus <args>   # Run incus CLI commands on the configured remote
#   just test           # Run tests with coverage, then report it
#   just test-e2e       # Also run remote end-to-end tests against a real engine
#   just test-log       # Plain text of the newest run's log
#
# The test recipes follow the incus-compose approach: one `test` recipe whose
# environment knobs (TEST_PROCS, TEST_TIMEOUT) can be overridden per call, JSON
# logs under work/logs, and coverage via covdata so subprocesses count too.

set shell := ["bash", "-euo", "pipefail", "-c"]
# Pass args as real positional parameters so "$@" preserves shell metacharacters
# (e.g. a -run 'TestA|TestB' pattern is not split on the pipe).
set positional-arguments
# Load .env (INCUS_REMOTE etc.) into every recipe's environment.
set dotenv-load

v_test_procs := env("TEST_PROCS", "2")

# How long one run may take.
v_test_timeout := env("TEST_TIMEOUT", "20m")

[private]
default:
    @just --list

# Build the octoctl binary into dist/octoctl.
build:
    #!/usr/bin/env bash
    set -euo pipefail
    version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
    mkdir -p dist
    go build -ldflags "-X main.version=${version}" -o dist/octoctl ./cmd/octoctl

# Run octoctl from source with the same version stamp as `just build`.
[doc("Run octoctl from source: just run --help")]
run *args:
    @go run -ldflags "-X main.version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)" ./cmd/octoctl {{ args }}

# Run commands on the configured Incus remote: just incus list
[doc("Run incus CLI commands against INCUS_REMOTE (default: local)")]
incus *args:
    @echo "Using remote '${INCUS_REMOTE-"local"}': incus $*" >&2
    @incus "$@"

# Run tests, then report coverage.
#
# covdata rather than -coverprofile, because the CLI is exercised as a
# subprocess and lands in no test binary's profile: -test.gocoverdir sends
# `go test`'s coverage to the same directory, and textfmt merges them.
# -args must go last. `|| status=$?` because the justfile shell is -e and the
# report has to run on a failing suite too.
#
#   just test                          # everything
#   just test ./internal/octo/... -run TestX    # one package / pattern
[doc("Run tests, then report coverage")]
test folder="./..." *args:
    mkdir -p work/logs
    # Detect compose operators by binary presence; a caller-provided
    # OCTOCTL_TEST_E2E_OPERATORS wins. go test treats a set list as
    # authoritative and fails hard on a listed operator that does not work.
    detected=""; for pair in incus:incus-compose nerdctl:nerdctl podman:podman docker:docker; do bin="${pair##*:}"; if command -v "${bin}" >/dev/null 2>&1; then detected="${detected:+${detected},}${pair%%:*}"; fi; done; \
    export OCTOCTL_TEST_E2E_OPERATORS="${OCTOCTL_TEST_E2E_OPERATORS:-${detected}}"
    version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"; \
      export DATE=`date +%Y%m%d-%H%M%S`; \
      export OCTOCTL_TEST_COVERDIR="${PWD}/work/covdata/${DATE}"; \
      mkdir -p "${OCTOCTL_TEST_COVERDIR}"; \
      status=0; \
      gotestsum --hide-summary=skipped --format testname --jsonfile=work/logs/${DATE}.json --packages={{ folder }} \
        --post-run-command "bash -c 'echo; echo Slowest tests; gotestsum tool slowest --num 10 --jsonfile work/logs/${DATE}.json'" \
        -- -ldflags="-X main.version=${version}" \
        -race -parallel {{ v_test_procs }} -timeout {{ v_test_timeout }} -cover -covermode atomic -coverpkg ./... -v "${@:2}" \
        -args -test.gocoverdir="${OCTOCTL_TEST_COVERDIR}" || status=$?; \
      go tool covdata textfmt -i="${OCTOCTL_TEST_COVERDIR}" -o work/logs/${DATE}-cover.out; \
      just cover work/logs/${DATE}-cover.out; \
      exit ${status}

# Run tests with the race detector (alias for `just test`, which already sets -race).
test-race folder="./..." *args="":
    @just test {{ folder }} {{ args }}

# Run remote end-to-end tests against every available Compose engine.
# The Go test fans out per engine (one subtest each) over
# OCTOCTL_TEST_E2E_OPERATORS (comma-separated: incus,nerdctl,podman,docker;
# unset means all). Needs a reachable engine, e.g. INCUS_REMOTE for incus.
[env("OCTOCTL_TEST_E2E", "1")]
[env("TEST_TIMEOUT", "60m")]
test-e2e folder="./..." *args:
    @just test {{ folder }} "${@:2}"

# Regenerate cupaloy snapshots under test/snapshots/, then review the diff
# before committing (snapshot hygiene).
update-snapshots folder="./...":
    UPDATE_SNAPSHOTS=true go test {{ folder }} -count=1

#   just cover                          # the newest run
#   just cover work/logs/X-cover.out    # a profile you name
#   just cover work/covdata/X           # a covdata directory, converted first
#
# TESTED drops the packages with no test files, which is the set a plain
# -coverprofile run measures. It is there to show TOTAL is comparable to one.
[doc("Per-package and total statement coverage of a run")]
cover profile="":
    #!/usr/bin/env bash
    set -euo pipefail

    profile="{{ profile }}"
    if [[ -z "${profile}" ]]; then
      for candidate in work/logs/*-cover.out; do
        [[ -f "${candidate}" ]] || continue
        [[ -z "${profile}" || "${candidate}" -nt "${profile}" ]] && profile="${candidate}"
      done
    fi

    if [[ -d "${profile}" ]]; then
      dir="${profile}"
      profile="${dir%/}.out"
      go tool covdata textfmt -i="${dir}" -o "${profile}"
    fi

    if [[ -z "${profile}" || ! -f "${profile}" ]]; then
      echo "no coverage profile: run just test first" >&2
      exit 1
    fi

    echo "Profile: ${profile}"
    echo

    # A package is "tested" when it ships test files, which is what the old
    # -coverprofile run measured. Through the environment, not -v: the list has
    # newlines in it, which POSIX awk rejects in a -v value.
    export TESTED
    TESTED=$(go list -f '{{ "{{" }} if or .TestGoFiles .XTestGoFiles {{ "}}" }}{{ "{{" }} .ImportPath {{ "}}" }}{{ "{{" }} end {{ "}}" }}' ./... | grep -v '^$')

    # Sorted by sort, not in awk: asorti is a gawk extension and the CI runner
    # has mawk.
    rows=$(awk '
      NR == 1 { next }
      {
        split($1, at, ":")
        pkg = at[1]
        sub(/\/[^\/]*$/, "", pkg)
        stmts[pkg] += $2
        if ($3 > 0) covered[pkg] += $2
      }
      END {
        for (pkg in stmts) printf "%s %d %d\n", pkg, stmts[pkg], covered[pkg]
      }
    ' "${profile}" | sort)

    printf '%-52s %7s %9s %9s\n' PACKAGE STMTS COVERED PERCENT

    echo "${rows}" | awk '
      BEGIN {
        split(ENVIRON["TESTED"], t, "\n")
        for (i in t) istested[t[i]] = 1
      }
      {
        printf "%-52s %7d %9d %8.1f%%\n", $1, $2, $3, $2 ? 100 * $3 / $2 : 0
        total += $2; totalCovered += $3
        if (istested[$1]) { tstmt += $2; tcov += $3 }
      }
      END {
        printf "\n%-52s %7d %9d %8.1f%%\n", "TESTED", tstmt, tcov, tstmt ? 100 * tcov / tstmt : 0
        printf "%-52s %7d %9d %8.1f%%\n", "TOTAL", total, totalCovered, total ? 100 * totalCovered / total : 0
      }
    '

#   just test-log                          # everything the run printed
#   just test-log -p 'FAIL|Error:'         # only matching lines (extended regex)
#   just test-log -t TestOctoUpgrade       # only one test's output
#   just test-log -f | tee run.log         # follow even though piped
#
# On a terminal it follows until Ctrl-C, so it can be started while a run is
# going; piped it reads once and exits unless -f says to keep following. The
# newest log is picked at startup, so a run launched after this is not the one
# being followed.
[doc("Plain text of the newest work/logs/*.json. Follows on a terminal")]
test-log *args:
    #!/usr/bin/env bash
    set -euo pipefail

    usage() {
      cat <<'EOF'
    Usage: just test-log [options]

      -p, --pattern REGEX  only lines matching this extended regex
      -t, --test NAME      only one test's output, matched by prefix
      -f, --follow         follow even when not on a terminal, e.g. when piped
      -h, --help           this
    EOF
    }

    # Long options, and an unknown one an error rather than something taken for a
    # pattern. util-linux's, which is the only getopt that does either. It signals
    # that by exiting 4 on --test, so this has to run outside set -e.
    set +e
    getopt --test >/dev/null
    getopt_rc=$?
    set -e

    if ((getopt_rc != 4)); then
      echo "util-linux getopt is missing" >&2

      exit 1
    fi

    pattern=""
    test=""
    follow=""

    set +e
    parsed=$(getopt -n "just test-log" \
      -o p:t:fh \
      -l pattern:,test:,follow,help \
      -- "$@")
    getopt_rc=$?
    set -e

    if ((getopt_rc != 0)); then
      usage >&2

      exit 2
    fi

    eval set -- "${parsed}"

    while true; do
      case "$1" in
        -p | --pattern) pattern="$2"; shift ;;
        -t | --test) test="$2"; shift ;;
        -f | --follow) follow=1 ;;
        -h | --help) usage; exit 0 ;;
        --) shift; break ;;
      esac

      shift
    done

    if (($#)); then
      echo "extra arguments: $* - --help lists the options" >&2

      exit 2
    fi

    log=""
    for candidate in work/logs/*.json; do
      [[ -f "${candidate}" ]] || continue
      [[ -z "${log}" || "${candidate}" -nt "${log}" ]] && log="${candidate}"
    done

    if [[ -z "${log}" ]]; then
      echo "no test log yet: run just test first" >&2
      exit 1
    fi

    echo "Log: ${log}" >&2

    # gotestsum's own lines already end in a newline, so trim jq's.
    select='select(.Action == "output")'
    if [[ -n "${test}" ]]; then
      select="${select} | select(.Test != null and (.Test | startswith(\"${test}\")))"
    fi

    # Follow on a terminal, or anywhere -f says to. Piped without it,
    # `| grep FAIL` would never see EOF and hang instead of answering, which is
    # how this gets used from a script.
    if [[ -n "${follow}" ]]; then
      reader=(tail -n +1 -F "${log}")
    else
      reader=(cat "${log}")
    fi

    set +e
    if [[ -z "${pattern}" ]]; then
      "${reader[@]}" | jq --unbuffered -r "${select} | .Output | rtrimstr(\"\n\")"
    else
      "${reader[@]}" | jq --unbuffered -r "${select} | .Output | rtrimstr(\"\n\")" \
        | grep --line-buffered -E "${pattern}"
    fi
    status=$?
    set -e

    # 2 is Ctrl-C, which is the only way out of a follow.
    if [[ "${status}" == 2 ]]; then
      exit 0
    fi

    # 141 is a closed pipe, which is what `just test-log | head` looks like.
    if [[ "${status}" == 141 ]]; then
      exit 0
    fi

    if [[ "${status}" == 1 && -n "${pattern}" ]]; then
      echo "nothing matching '${pattern}'" >&2
      exit 0
    fi

    exit "${status}"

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

    for pkg in ./internal/schema/... ./internal/config/... ./internal/secrets/...; do
        check "$pkg" "^${mod}/(internal/(render|octo|operator)|cmd)(/|$)" "internal render, octo, operator, or cmd"
    done

    check ./internal/render/... "^${mod}/(internal/(octo|operator)|cmd)(/|$)" "internal octo, operator, or cmd"
    check ./internal/octo/... "^${mod}/(internal/operator|cmd)(/|$)" "internal operator or cmd"
    check ./internal/operator/... "^${mod}/cmd(/|$)" "cmd"

    for pkg in ./internal/git/... ./internal/trust/... ./internal/tools/...; do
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
