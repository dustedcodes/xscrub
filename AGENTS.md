# AGENTS.md

Default context, guiding principles, and engineering standards for agentic work on `github.com/dustedcodes/xscrub`.

---

## 1. Repository Overview

A command-line tool that scrubs a user's X (formerly Twitter) history (posts, replies, reposts and likes) using the list of everything they ever did from their X data archive, and unfollows accounts listed in a text file. It talks to X either through the official pay-per-use X API v2 (OAuth 2.0 or OAuth 1.0a) or, for free, through x.com's internal GraphQL API with the user's logged-in browser session.

- **Module**: `github.com/dustedcodes/xscrub`
- **Go version**: defined in `go.mod`; keep it on the latest stable patch release (bump it promptly when `govulncheck` reports a standard-library vulnerability).
- **Default branch**: `main`
- **Kind**: application
- **Commands**: `estimate`, `purge` (posts, replies, reposts), `unlike` (likes), `unfollow` (accounts listed in a text file), `login` / `logout` (OAuth 2.0 for api mode), `version`. The user guide is `README.md`.
- **Modes**: `api` uses the paid X API v2 (`internal/xapi`); `web` uses x.com's undocumented GraphQL API (and, for unfollowing, its internal REST endpoint) with the user's browser cookies (`internal/xweb`). Both are driven by the same `internal/purge` runner.

---

## 2. Core Guiding Principles

Every change — new package, refactor, bug fix, or API addition — must follow four primary principles:

### A. Security First

Assume all external input (HTTP requests, headers, paths, query strings, uploads, tokens, ciphertexts, stored hashes, config and `.env` files) is untrusted and potentially adversarial.

- **Fail closed by default**: Empty allowlists deny everything; unknown key IDs, expired tokens, and invalid signatures are rejected; untrusted peers cannot spoof proxy headers. An ignored error must never leave a security control disabled.
- **No secrets in logs or errors**: Redact sensitive headers (`Authorization`, `Cookie`, `Set-Cookie`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`) and omit URL query strings by default; never echo raw input lines, credentials, keys, or password hashes into log or error messages.
- **Modern cryptography & constant-time checks**:
  - Use authenticated encryption (**AES-GCM AEAD**, e.g. `cipher.NewGCMWithRandomNonce`) rather than unauthenticated modes.
  - Use `crypto/subtle.ConstantTimeCompare` and `crypto/hmac.Equal` for all secret/MAC comparisons — never hand-roll equality loops.
  - Use strong memory-hard password hashing (**Argon2id**) with bounded parameter validation, so crafted stored hashes cannot cause CPU/memory DoS.
  - Generate randomness with `crypto/rand`, never `math/rand`, for anything security-relevant.
  - Use `base64.RawURLEncoding.Strict()` when decoding security tokens to prevent trailing-bit malleability.
- **No panics or unbounded allocations on untrusted input**: Validate lengths, bounds, and divisors before slicing, allocating, or invoking crypto/parser primitives; cap input sizes; stream large I/O (`io.Copy`) instead of loading whole payloads into memory.
- **Prevent path traversal and open redirects**: Confine filesystem access with `os.OpenInRoot` / `os.Root` (or an `fs.FS`); build redirects with `url.URL` or normalized relative paths (collapsing leading `//` and backslashes) rather than interpolating raw `r.Host` or `r.RequestURI`.

### B. Misuse-Resistant Interfaces (Make Mistakes Impossible)

Design APIs so that the **safest path is the easiest and default path**, and dangerous mistakes are either prevented at compile time or require explicit, self-documenting opt-in.

- **Safe defaults, explicit opt-in for risk**: Sensitive data stays redacted unless the caller explicitly enables it; trust decisions (e.g. trusted proxy CIDRs) must be configured explicitly, never assumed.
- **Strong types over raw strings**: Use `netip.Addr`/`netip.AddrPort`/`netip.Prefix`, `time.Duration`, `slog.Leveler`, typed enum strings, and typed option structs instead of loosely typed strings, raw `int` seconds, or `any`.
- **Consistent API shapes**:
  - Options structs are passed **by value** and their zero value means safe defaults.
  - No `enable bool` parameters: callers omit a component to disable it.
  - Context and map-style lookups return `(value, ok bool)`.
  - Report failures with `error` values, not `(ok bool, message string)` pairs; verification functions return `nil` only on success.
  - Function types are defined types (`type CheckFunc func(...)`), not aliases, unless an alias is needed for interoperability with the standard library (e.g. `func(http.Handler) http.Handler`).
  - Prefer one constructor with explicit arguments over several `NewXWithY` variants.
- **Return errors instead of panicking**: Constructors and decoders return errors; `panic` is reserved for true programmer bugs that cannot be expressed in the type system.
- **Defensive ownership**: Clone caller-provided slices/maps (especially cryptographic keys and allowlists) on construction so caller mutation cannot corrupt internal state, and never mutate caller backing arrays.
- **Design for rotation and migration**: Version wire formats (e.g. `v1.<kid>.<payload>`) and support upgrade signalling (e.g. `needsUpgrade` on password verification, key IDs for key rotation) so keys and algorithms can be rotated with zero downtime.

### C. Minimal External Dependencies (Prefer the Go Standard Library)

Keep external dependencies as few as possible to minimize supply-chain risk, maintenance burden, and transitive dependency bloat.

- **Prefer the official Go standard library**: Use `crypto/*`, `net/netip`, `os.Root`, `slices`, `maps`, `cmp`, `iter`, `log/slog`, `testing/slogtest`, `testing/synctest`, etc. instead of third-party packages.
- **Avoid adding new external dependencies**: Treat adding a module to `go.mod` as a last resort — only when the capability cannot be safely and reasonably built on the standard library and the dependency is well-maintained and trustworthy. `golang.org/x/*` modules are preferred over other third-party modules.
- **Drop dependencies when the standard library catches up**: When a newer Go release provides an equivalent, migrate to it and remove the external dependency.

### D. Avoid Code Duplication (Single Source of Truth)

Avoid duplicating logic across packages or within a package so bugs, security fixes, and edge cases only have to be solved once and behaviour never drifts.

- **One owner per responsibility**: Compose existing packages instead of re-implementing their behaviour elsewhere (e.g. one package owns all reverse-proxy header parsing and trust checks; everything else delegates to it).
- **Share non-public helpers via `internal/`**: When several packages need the same low-level parsing, validation, or normalization logic that does not belong in a public API, extract it into a focused package under `internal/` rather than copying helpers.
- **Reuse existing packages**: Prefer sibling packages in this repository over duplicating local utilities.

---

## 3. Repository Layout & Package Invariants

Record every package here with its purpose and the invariants that must not regress. Update this table in the same commit that adds a package or changes an invariant.

| Directory | Purpose | Key Invariants (Do Not Regress) |
|---|---|---|
| `.` (`main`) | CLI: flag parsing, commands, confirmation prompt, credential selection, token file storage | Destructive commands print the plan and require typing the verb (`delete`/`unlike`/`unfollow`) unless `-yes`; `-dry-run` never contacts X or creates the progress file. Credentials come only from the environment or the 0600 token file, never from flags (shell history). Credentials, including the OAuth 2.0 scopes a command needs (`follows.write` for `unfollow`), are checked before the confirmation prompt. The OAuth 2.0 token is written atomically (temp file + rename) with mode 0600. The browser opener only accepts `https` URLs. |
| `internal/archive` | Reads posts and likes from an X data archive (`.zip` or extracted folder) | Never panics on malformed archive files (fuzzed: `FuzzLoad`). IDs are de-duplicated across `-partN` files and sorted newest first. Reads only `data/tweets*.js` / `data/like*.js`. |
| `internal/purge` | Item model, cost and time estimates, the resumable runner, the like-then-unlike workaround | An item is recorded as done only after its final request succeeds, so every action is safe to retry (including after a rate limit between re-like and unlike). Non-fatal per-item failures are not recorded, so reruns retry them. `ErrFatal` stops the run immediately. Rate limits are waited out, never treated as failures. `purge` never selects likes or follows; `unlike` only selects likes; `unfollow` only selects follows from the `-users` file. Kind parsing never panics (fuzzed: `FuzzParseKinds`). |
| `internal/userlist` | Reads the accounts to unfollow from a text file (`@handle`, profile URL, `id:<user ID>`) | Never panics on malformed input (fuzzed: `FuzzParse`). Input is capped at `MaxFileSize`. Every returned user has exactly one of a validated numeric ID or a lower-case handle of `[A-Za-z0-9_]{1,20}`. Bare numbers are rejected as ambiguous. Only x.com/twitter.com profile URLs are accepted. Errors name the line number but never echo its contents. |
| `internal/state` | Append-only JSON Lines progress file | Files are created 0600. A line cut short by a crash is skipped (the item is retried), and the next entry always starts on a new line. Never panics on a corrupt file (fuzzed: `FuzzRead`). |
| `internal/xapi` | Official X API v2 client; OAuth 2.0 (PKCE login, refresh) and OAuth 1.0a signing | Spend is counted only for 2xx responses. A 401 triggers at most one token refresh and retry. A looked-up user ID is validated as numeric before it is put in a URL path. Refreshed tokens are saved before use (X rotates refresh tokens). The login callback only listens on loopback, compares `state` in constant time and checks it before anything else. Only auth/billing problems are fatal; a 403 about one post is not. OAuth 1.0a returns an error instead of panicking under `GODEBUG=fips140=only`. Response classification never panics (fuzzed: `FuzzClassify`). |
| `internal/xweb` | x.com web-session client and discovery of query IDs and the public bearer token | Session cookies are only sent to x.com, never to the script bundle. The bundle URL must be on x.com's host or `abs.twimg.com`. 401/403/404 (stale query ID) are fatal. Unfollow uses the REST `friendships/destroy.json` endpoint (bearer only, no query ID); there, only X's "user not found/suspended" error codes mean `ErrGone`, and a 404 without one is fatal, so a removed endpoint can never mark accounts as unfollowed. Bundle parsing and response classification never panic (fuzzed: `FuzzParseBundle`, `FuzzClassify`, `FuzzClassifyUnfollow`). |
| `internal/httpx` | Shared HTTP helpers: send-and-read with a size cap, error snippets, rate-limit reset parsing | Response bodies are always closed and read with a limit. Snippets are truncated on a UTF-8 boundary (fuzzed: `FuzzSnippet`). |
| `internal/out` | User-facing terminal output with a sticky write error | After the first write error nothing more is written and `Err` reports it; commands return it instead of ignoring it. |

---

## 4. Coding, Linting & Concurrency Standards

- **Modern Go idioms**: Use `any` (not `interface{}`), `slices`/`maps`/`cmp`, range-over-func iterators, `strings.SplitSeq`, `WaitGroup.Go`, `slog.DiscardHandler`, and `for range N` where appropriate. Follow `modernize` suggestions.
- **Logging**: Use `log/slog` with structured attributes (enforced by `sloglint`); never `fmt.Print*` or the `log` package in production code.
  - *xscrub*: the CLI has no logging. User-facing output (plans, prompts, progress, results) is written to the command's `stdout`/`stderr` writers through `internal/out`, whose sticky error must be returned, never dropped.
- **Linter**: `golangci-lint` **v2** configured via `.golangci.yml` (`version: "2"`).
  - Enabled linters include `gosec` (audit mode), `govet` (all except `fieldalignment`), `errcheck` (`check-type-assertions` + `check-blank`), `errorlint`, `forcetypeassert`, `depguard` (stdlib-only allowlist), `forbidigo` (bans `fmt.Print*` and `log.*` in production code), `noctx`, `contextcheck`, `canonicalheader`, `bidichk`, `asciicheck`, `modernize`, `gocritic`, `revive`, `sloglint`, `spancheck`, `thelper`, `tparallel`, `usetesting`, `usestdlibvars`, `nolintlint`.
  - Formatters: `gofumpt` and `goimports` via `golangci-lint fmt` (or `./build.sh fmt`).
  - Any `//nolint` directive must have no space before `nolint`, name the exact linter(s), and include a justification (e.g. `//nolint:gosec // reason`). Fix the code rather than suppressing where possible.
- **Errors**: Wrap with `fmt.Errorf("...: %w", err)` and branch with `errors.Is`/`errors.As`, never by matching error strings.
- **Concurrency**: HTTP handlers/middleware, `slog.Handler` implementations, and constructed long-lived types must be goroutine-safe and verified under `go test -race`. Treat constructed values as immutable; any state that must change at runtime is guarded by a mutex and exposed only through lock-safe accessors. Every goroutine must have a clear owner and shutdown path (`context.Context` cancellation).
- **Documentation**: Every package has a package doc comment, and every exported type, function, method, and constant has a godoc comment. Keep `README.md` (and `SECURITY.md` where relevant) up to date when public APIs, defaults, or behaviour change.
- **Good test coverage is mandatory for every change**: New or changed code ships with tests covering happy paths, error and malformed inputs, security boundaries, and concurrency where applicable (see Section 6). Do not reduce existing coverage.

---

## 5. Library-Specific Rules

Apply this section when the module is a library imported by other modules. Applications may adopt it selectively.

- **Sentinel errors**: Every package that can fail exports sentinel errors (`var ErrX = errors.New("<pkg>: ...")`), and returned errors wrap them (`fmt.Errorf("...: %w", ErrX)`) so callers can branch with `errors.Is`. Packages under `internal/` are the exception: they export no sentinels, their messages carry no package prefix, and public packages wrap their errors under their own sentinel.
- **Guard nil/zero-value receivers**: Exported methods on types that require a constructor must never panic on a `nil` or zero-value receiver; return an `ErrUninitialized` sentinel (or `false` for boolean checks such as `Verify`) instead. Types with safe zero values must still guard `nil` receivers.
- **Security-enforcing constructors fail closed**: When a constructor of a security control returns an error, it also returns a deny-all value, so a caller that ignores the error does not silently lose the control.
- **Minimal exported surface**: Export only what callers need; keep helpers unexported or in `internal/`.
- **Testable examples**: Provide `Example*` functions for the main entry points so usage examples compile and appear on pkg.go.dev.
- **Semantic import versioning**: Once on `v1+`, a breaking change that cuts `v2.0.0+` must also update the module path in `go.mod` and all internal imports to `/v2`.

---

## 6. Verification & Testing Requirements

Run the full check suite before concluding any code change:

```bash
./build.sh
```

Which executes:
```bash
go mod tidy
go mod verify
go build ./...
go vet ./...
go test -race -count=1 -timeout 60s -cover ./...
GODEBUG=fips140=only go test -count=1 -timeout 60s ./...
golangci-lint fmt --diff
golangci-lint run ./...
govulncheck ./... # when installed
```

Additional harness commands in `./build.sh`:
- `./build.sh fuzz [duration]` — auto-discovers and runs every `Fuzz*` target across all packages (default `2s` each).
- `./build.sh cover` — runs tests with `-race` and prints a per-function coverage breakdown.
- `./build.sh cross` — verifies cross-compilation for `linux/amd64`, `darwin/arm64`, and `windows/amd64`.
- `./build.sh fmt` — formats all Go files in place with `golangci-lint fmt`.
- `./build.sh hooks` — installs the Cocogitto `commit-msg` hook (`cog install-hook commit-msg`).
- `./build.sh all` — runs `check`, `cross`, and `fuzz`.

Testing expectations:
- **Every package must have tests** covering happy paths, error/malformed inputs, security boundaries (spoofing, tampering, open redirect, path traversal, oversized input, nil inputs), and concurrency where applicable.
- **Executable repository invariants** (`invariants_test.go`): `go test ./...` automatically verifies stdlib-only `go.mod`, test coverage presence for every package, `AGENTS.md` package and `Fuzz*` target sync, `.gitignore` personal-data protections, and SHA-pinned GitHub Actions.
- **Sandbox-safe tests (no loopback TCP sockets)**: HTTP client and OAuth login tests use in-memory `http.RoundTripper` (`httptest.ResponseRecorder`) and `net.Pipe()` listeners instead of `httptest.NewServer`, so the entire suite passes identically in network-isolated agent sandboxes and CI.
- **Personal local data**: Never read, print, modify, or commit personal local files that may sit in `.archives/`, `.envrc`, `*.jsonl`, `cookies*.json`, or `x-oauth2-token.json`.
- **Test helpers must call `t.Helper()`** and tests must use `t.Context()` (enforced by `thelper` and `usetesting`).
- **Deterministic time**: Use `testing/synctest` for time-dependent code instead of injecting clocks or sleeping.
- **Known-answer tests**: Pin cryptographic constructions and wire formats with known-answer test vectors (RFC vectors where available).
- **Fuzz testing**: Parsers, decoders, and cryptographic verification paths must have native `Fuzz*` targets. Run all targets with `./build.sh fuzz` (or a single target with `go test -run='^$' -fuzz='^<Target>$' -fuzztime=2s <pkg>`).
- **FIPS 140-only mode**: The module must keep passing `GODEBUG=fips140=only go test ./...` (use FIPS-approved constructions such as `cipher.NewGCMWithRandomNonce` and HMAC keys of at least 112 bits). This only enforces standard-library cryptography; algorithms from `golang.org/x/crypto` (e.g. Argon2id) are not FIPS-approved even when tests pass. Only drop this step if a required dependency makes it impossible, and document why here.
  - *xscrub exception*: OAuth 1.0a (`internal/xapi/oauth1.go`) can only sign with HMAC-SHA1, the one method the protocol and X support. Under `GODEBUG=fips140=only` it returns an error pointing the user to `xscrub login` (OAuth 2.0) instead of panicking, and its tests assert that error. Everything else runs unchanged in FIPS 140-only mode.

---

## 7. Commit Messages & Automated Releases

Write every commit message as a [Conventional Commit (v1.0.0)](https://www.conventionalcommits.org/): CI rejects pull requests whose commits fail `cog verify`, and Cocogitto derives the next release version from the commit types below.

Format:
```text
<type>[optional scope][!]: <short imperative description>

[optional body]

[optional footer(s), e.g. BREAKING CHANGE: <description>]
```

Allowed types and their automated SemVer release impact:

| Type | SemVer Bump | Purpose |
|---|---|---|
| `feat` | **minor** (`0.X.0`) | New capability or feature |
| `fix` | **patch** (`0.0.X`) | Bug fix |
| `security` | **patch** (`0.0.X`) | Security hardening or vulnerability fix |
| `perf` | **patch** (`0.0.X`) | Performance improvement |
| `revert` | **patch** (`0.0.X`) | Revert of a previous commit |
| `feat!` / `fix!` / `BREAKING CHANGE:` | **major** (`X.0.0`) | Breaking change |
| `docs`, `refactor`, `test`, `ci`, `build`, `chore`, `style` | *(none)* | Non-release maintenance (unless marked breaking with `!`) |

Release rules:
- Every push/merge to the default branch runs the `Release` job in `.github/workflows/build.yml` after `Build & Test`, `Lint & Format`, and `Vulnerability Check` pass.
- **Cocogitto** (configured in `cog.toml`) determines the next SemVer version from Conventional Commits since the previous tag, updates `RELEASE_NOTES.md`, creates a `[skip ci]` release commit and `vX.Y.Z` tag, and pushes both. Never edit `RELEASE_NOTES.md` or create version tags by hand.
- Pull requests are validated in CI (`Commit Conventions` job) via `cog verify`. Locally, run `cog check` or install the hook with `cog install-hook commit-msg`.

---

## 8. CI/CD & Supply-Chain Rules

- **GitHub Actions** (`.github/workflows/build.yml`):
  - Keep top-level `permissions: contents: read` and `persist-credentials: false` on all read-only jobs; grant `contents: write` only on the `release` job.
  - **SHA-pin all GitHub Actions** to exact commit SHAs with trailing version comments (e.g. `# v7`, `# v4.2.0`) so Dependabot can update them safely. Never reference actions by tag or branch alone.
  - Pin `golangci-lint-action` to an explicit minor version (avoid `version: latest`), and keep it in step with the version used locally.
  - Maintain the `Build & Test` (`go mod tidy -diff`, cross-compile check, `-race` + coverage summary, plus a `GODEBUG=fips140=only` step), `Lint & Format` (`golangci-lint`, `fmt --diff`, `shellcheck build.sh`), `Fuzz Smoke Test` (`./build.sh fuzz`), `Vulnerability Check` (`govulncheck`), `Commit Conventions` (PRs), and `Release` (default-branch pushes) jobs.
  - Never interpolate untrusted event data (`github.event.*` titles, bodies, branch names) directly into `run:` scripts; pass it through `env:` instead.
- **Dependabot** (`.github/dependabot.yml`): Keep weekly updates active for both `gomod` and `github-actions`.
