# AGENTS.md

Context for AI agents (and new contributors) working in this repository.

## Project shape

Single-binary Prometheus exporter for [oMLX](https://github.com/jundot/omlx). Go,
standard library only — **never add dependencies**. `package main` split by
concern: `config.go` (settings cascade + key sources), `schemas.go` (upstream
payload types + the pinned counter/gauge classification rule), `scrape.go`
(fetch fan-out), `prices.go` (opt-in provider pricing — the only external
egress, off by default), `render.go` (text format 0.0.4), `main.go` (flags +
server). `dashboards/` holds the Grafana dashboard + its generator (see
Conventions).

## Commands

Full gate — run before every commit, all must pass:

```sh
gofmt -l . && go vet ./... && golangci-lint run && go test -race ./... && go build ./... && ./test/smoke.sh
```

- Lint: `golangci-lint` v2 with `.golangci.yml` (line length 120 + standard
  set; errcheck exclusions for non-actionable ResponseWriter/test-handler
  writes). No line-length tool exists in the official toolchain; this is the
  community standard.
- Smoke success contract: every check line prefixed `ok:`, final line
  `SMOKE TEST PASSED`; failures print `FAIL: <desc>` with the pattern.
- Regenerate the golden exposition after intentional render changes:
  `UPDATE_GOLDEN=testdata/golden.txt go test -run TestRenderGolden`, review
  the `git diff` of that file, and commit it with the change.

## Invariants — do not break

- **Key handling.** The main API key never appears in argv, logs, metrics,
  error messages, flags, or config files. Sources, in precedence order:
  `OMLX_ADMIN_KEY` env → macOS Keychain (service `omlx-exporter` by default,
  account `$USER` with `os/user` fallback) → `OMLX_ADMIN_KEY_FILE`. The
  keychain lookup passes only `-s <service> -a <account> -w`; the secret
  travels on the stdout pipe (argv shape is asserted by stub tests).
- **Loopback only.** Every oMLX polling hop (including redirects) must satisfy
  `validateLoopback`. Non-loopback `--omlx` is a startup refusal, not a warning.
  The sole scoped exception is the opt-in pricing poller (`--prices`, default
  off): public unauthenticated https, never follows redirects, sends no
  credentials (`prices.go`). `--prices` unset ⇒ zero non-loopback connections,
  and `test/smoke.sh` pins "prices off by default" (no `omlx_price_*` series).
- **Gauges vs counters.** Window aggregates roll down as data ages out; never
  expose them with counter semantics. `*_total` counters come only from the
  pinned mapping in `schemas.go` (the "Pinned cumulative mapping" header
  states the rule: a field is a counter only when live `--dump` captures
  prove it never decreases between scrapes; upstream persists these totals
  in `~/.omlx/stats.json` with explicit clear controls — reset-on-restart is
  unproven, and `increase()` handles any reset). Adding counter fields requires fresh captures plus
  mock+smoke fixtures in the same commit; `test/smoke.sh` fails on any
  `*_total` family outside the pinned set.
- **Mock fixtures are smoke-pinned contract.** `test/mock/main.go` values are
  asserted by `test/smoke.sh` (usage: llama-3.1-70b 40 requests, 38 timed,
  cache efficiency 0.4286, generation tps 16.386, prefill tps 580.9; models
  serialized in the live array-of-`{model_id}` form — the exporter also
  decodes the documented map form, unit-pinned via the golden;
  gpt-oss-20b null speed fields → seconds/tps/efficiency series omitted, int
  gauges kept; model id `qwen3-32b "special"/slash` exercises label escaping.
  stats: requests_total 4321, tokens 1000000/25000/900000, uptime 3600.5,
  cache_efficiency 90.5; activity: llama-3.1-70b pinned+loading true,
  active/waiting requests 2/1, gpt-oss-20b null idle + ttl 60.5;
  status (/api/status, scraped): version 0.8.10 (→ server_info
  version label);
  runtime_cache: llama-3.1-70b hits 2860,
  prefix_tokens_saved 22574352, escaped special model present, gpt-oss-20b
  absent; prices (/api/v1/models, opt-in): opus-5.5 4/0.2/5/20 USD/M,
  gpt-6-sol 2/0.2/-/10 (null cache_write omitted), :free and negative-router
  entries pin the allowlist/negative skips). Changing a fixture requires
  updating smoke expectations in the same commit.
- **Linux CI compatibility.** `go test`/smoke run on ubuntu runners: nothing
  may require macOS tools at test time (the keychain is exercised via the
  `securityBinary` stub; tests must also isolate from the developer's real
  keychain by overriding it, see `TestResolveAdminKey*`).
- **Settings cascade.** flags > `~/.config/omlx-exporter/config.json`
  (`$XDG_CONFIG_HOME` respected) > defaults. Secrets live in none of these.

## Conventions

- Commits: one concern each, single-line message, no `Co-Authored-By`;
  doc changes ride with the code they document; `go.mod`-adjacent files commit
  with the code that introduces their paths.
- Keep the repo product-neutral: no personal infrastructure names, no
  references to the third-party project sharing this name.
- `scripts/common.sh` is shared by `deploy.sh` (dev, build-from-clone) and
  `install.sh` (release binary, checksum-verified). Gate/plist logic changes
  go there, and must keep `--dry-run` side-effect-free.
- `dashboards/omlx-analytics.json` is generated — edit
  `dashboards/build_dashboard.py` and regenerate with
  `python3 dashboards/build_dashboard.py` (stdlib only); never hand-edit the
  JSON (the next regeneration silently drops the change).
- The install secret gate mirrors the exporter's keychain lookup exactly
  (same binary path, account resolution, and config-file `keychainService`).

## CI & releases

- `ci.yml`: full gate on push to `main`, PRs, and every `v*` tag (release
  candidates run the same gate); darwin arm64/amd64 cross-builds included.
  Ubuntu runners are the compile/test box; all artifacts are darwin.
- `release.yml`: on any published release (incl. prereleases) uploads
  `omlx-exporter_<tag>_darwin_<arch>.tar.gz` + `.sha256`.
- Cut a release: `git tag vX.Y.Z && git push origin vX.Y.Z` then
  `gh release create vX.Y.Z --generate-notes`. Feature → minor, fixes → patch
  (0.x.y ordering discipline: e.g. new metric families = 0.3.0).
- Homebrew: the `hsienchiaolee/homebrew-tap` formula is bumped automatically on
  full releases by `bump-tap.yml` (needs the `HOMEBREW_TAP_TOKEN` repo secret;
  skipped without it). Manual fallback: `brew bump-formula-pr
  --tap=hsienchiaolee/homebrew-tap omlx-exporter`. Formula changes (not version
  bumps) go directly in the tap repo; the formula must keep passing
  `brew services info omlx-exporter` (Homebrew Service DSL uses
  `error_log_path`, not `error_path`) and `brew test omlx-exporter`.
