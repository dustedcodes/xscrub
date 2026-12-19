#!/usr/bin/env bash
set -euo pipefail

# If git metadata cannot be queried (for example in a restricted sandbox),
# disable VCS stamping so go build/test still work cleanly.
if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  export GOFLAGS="${GOFLAGS:+${GOFLAGS} }-buildvcs=false"
fi

step() {
  printf '==> %s\n' "$*"
}

cmd_check() {
  step "go mod tidy & verify"
  go mod tidy
  go mod verify

  step "go build"
  go build ./...

  step "go vet"
  go vet ./...

  step "go test -race -cover"
  go test -race -count=1 -timeout 60s -cover ./...

  step "go test (FIPS 140-only)"
  GODEBUG=fips140=only go test -count=1 -timeout 60s ./...

  step "golangci-lint fmt --diff"
  golangci-lint fmt --diff

  step "golangci-lint run"
  golangci-lint run ./...

  if command -v govulncheck >/dev/null 2>&1; then
    step "govulncheck"
    govulncheck ./...
  fi
}

cmd_fuzz() {
  local fuzztime="${1:-2s}"
  local found=0
  local pkg target
  while IFS= read -r pkg; do
    while IFS= read -r target; do
      [[ "${target}" == Fuzz* ]] || continue
      found=$((found + 1))
      step "fuzz ${pkg} ${target} (${fuzztime})"
      go test -run='^$' -fuzz="^${target}$" -fuzztime="${fuzztime}" "${pkg}"
    done < <(go test -list '^Fuzz' "${pkg}")
  done < <(go list ./...)
  if (( found == 0 )); then
    echo "no Fuzz* targets found" >&2
    exit 1
  fi
  step "fuzzed ${found} targets cleanly"
}

cover_profile=""
cleanup_cover() {
  if [[ -n "${cover_profile}" ]]; then
    rm -f "${cover_profile}"
  fi
}

cmd_cover() {
  cover_profile="$(mktemp "${TMPDIR:-/tmp}/xscrub-cover.XXXXXX")"
  trap cleanup_cover EXIT
  step "go test -race -coverprofile"
  go test -race -count=1 -timeout 60s -coverprofile="${cover_profile}" ./...
  step "coverage summary"
  go tool cover -func="${cover_profile}"
}

cmd_cross() {
  step "cross-compile linux/amd64"
  GOOS=linux GOARCH=amd64 go build ./...
  step "cross-compile darwin/arm64"
  GOOS=darwin GOARCH=arm64 go build ./...
  step "cross-compile windows/amd64"
  GOOS=windows GOARCH=amd64 go build ./...
}

cmd_fmt() {
  step "golangci-lint fmt"
  golangci-lint fmt
}

cmd_hooks() {
  if ! command -v cog >/dev/null 2>&1; then
    echo "cog is required to install commit-msg hooks (https://docs.cocogitto.io/)" >&2
    exit 1
  fi
  step "cog install-hook commit-msg"
  cog install-hook commit-msg
}

usage() {
  cat <<'EOF'
Usage: ./build.sh [command]

Commands:
  check (default)   mod tidy/verify, build, vet, race tests, FIPS tests, fmt diff, lint, vulncheck
  fuzz [duration]   run every Fuzz* target across all packages (default: 2s each)
  cover             run tests with -race and print per-function coverage summary
  cross             verify cross-compilation for linux/amd64, darwin/arm64, windows/amd64
  fmt               format all Go files in place with golangci-lint fmt
  hooks             install the Cocogitto commit-msg hook
  all               run check, cross, and fuzz
EOF
}

case "${1:-check}" in
  check) cmd_check ;;
  fuzz)  cmd_fuzz "${2:-2s}" ;;
  cover) cmd_cover ;;
  cross) cmd_cross ;;
  fmt)   cmd_fmt ;;
  hooks) cmd_hooks ;;
  all)   cmd_check; cmd_cross; cmd_fuzz "${2:-2s}" ;;
  -h|--help|help) usage ;;
  *)
    echo "unknown command: $1" >&2
    usage >&2
    exit 2
    ;;
esac
