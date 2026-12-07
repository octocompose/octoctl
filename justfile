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
# Recipes live in just/*.just by topic, same layout as ../incus-compose.

set shell := ["bash", "-euo", "pipefail", "-c"]
# Pass args as real positional parameters so "$@" preserves shell metacharacters
# (e.g. a -run 'TestA|TestB' pattern is not split on the pipe).
set positional-arguments
# Load .env (INCUS_REMOTE, VERSION) into every recipe's environment.
set dotenv-load

# Version stamp for build/run/test: VERSION from .env (see .env.sample) when
# set there, else git describe. Same scheme as ../incus-compose's build.just.
VERSION := env("VERSION", `git describe --tags --always --long --dirty="-dirty" 2>/dev/null || echo dev`)

import 'just/build.just'
import 'just/incus.just'
import 'just/test.just'
import 'just/checks.just'
import 'just/docs.just'

[private]
default:
    @just --list
