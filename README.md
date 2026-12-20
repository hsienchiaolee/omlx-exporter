# omlx-exporter

A small single-binary Prometheus exporter for [oMLX](https://github.com/jundot/omlx), a
local LLM server on Apple Silicon. It runs next to oMLX, polls oMLX's admin API over
loopback, and exposes Prometheus text-format metrics on `:9101/metrics`.

## Security posture

- **The main API key is required for `/admin/api/*`** (subkeys get 401). It is read from
  the `OMLX_ADMIN_KEY` env var, the macOS Keychain (generic password, service
  `omlx-exporter` by default, current user — auto-detected, no configuration), or a
  file path in `OMLX_ADMIN_KEY_FILE` (values from all sources are whitespace-trimmed).
  It is **never** accepted as a process arg and **never** logged.
- **Loopback-only polling:** the exporter refuses to start if `--omlx` points at a
  non-loopback host. The key only ever crosses the loopback interface.
- **`/metrics` has no auth.** The private LAN/VPN is the access control; expose
  `:9101` only on trusted networks. `/metrics` itself contains no secrets (the smoke
  test asserts the key never appears in the body).
- Non-`/metrics` paths return 404. Fetch errors are logged to stderr (key redacted by
  construction — it is never interpolated into error messages).

## Configuration

| Flag | Default | Meaning |
| --- | --- | --- |
| `--listen` | `0.0.0.0:9101` | address for `GET /metrics` |
| `--omlx` | `http://127.0.0.1:8000` | oMLX base URL — **must be loopback** |
| `--window` | `90d` | usage range polled (`24h`, `7d`, `90d`); grammar `digits` + `m/h/d/w`; `today` is reserved (the `range=today` scrape owns that label); becomes the `window` label |
| `--timeout` | `10s` | per-scrape upstream fetch timeout |
| `--keychain-service` | `omlx-exporter` | macOS Keychain service name to read the main API key from |
| `--dump` | — | print raw pretty JSON for `usage\|today\|stats\|activity\|status\|device-info` and exit |

Non-secret settings can live in `~/.config/omlx-exporter/config.json`
(`$XDG_CONFIG_HOME` respected) instead of flags — `keychainService`, `omlx`,
`listen`, `window`, `timeout` (Go duration string):

```json
{ "omlx": "http://127.0.0.1:8000", "window": "30d", "keychainService": "omlx-exporter" }
```

Precedence: **flags > config file > defaults**. Secrets live in neither flags
nor the config file — the key comes only from the sources below (a service
name is a label, not a secret, so it is safe to put in a flag).

Key sources, in precedence order: `OMLX_ADMIN_KEY` env var (explicit override) →
macOS Keychain item, service `omlx-exporter` by default (overridable via
`--keychain-service` / config `keychainService`; the recommended store on
macOS; seed or rotate with
`security add-generic-password -U -a "$USER" -s omlx-exporter -w`) →
`OMLX_ADMIN_KEY_FILE` pointing at a file (chmod 600) whose trimmed contents are the
bare key. One note: an SSH login does not itself unlock the login keychain — if no
console session has unlocked it, remote runs (`--dump`, manual) fall back to the env
var/file. At runtime the Keychain outranks the env file, so rotating the key means
re-running the command above, not editing `collector.env`. The `OMLX_ADMIN_KEY`
name is historical — the value is always oMLX's
**main API key**. Redirects are followed only while every hop stays loopback; a
redirect off-loopback is not followed (the target reports down).

Per scrape the exporter fetches, **concurrently** and with `Authorization: Bearer <key>`,
with the `--timeout` budget:

1. `GET /admin/api/usage?range=<window>` and `GET /admin/api/usage?range=today`
2. `GET /admin/api/stats?scope=alltime`
3. `GET /admin/api/activity`

## Metrics

All metrics are **gauges**. Model IDs go in the `model` label (backslash, quote,
newline, and tab are escaped, CR is dropped — per the exposition format); label
`window` is `today` for the `range=today` response and the `--window` value for the
other.

| Metric | Labels | Notes |
| --- | --- | --- |
| `omlx_collector_build_info` | `build` | always 1; build = git short SHA at deploy time |
| `omlx_target_up` | `target` = `usage-window` \| `usage-today` \| `stats-alltime` \| `activity` | 1 only on HTTP 200 **and** parseable JSON |
| `omlx_usage_history_enabled` | — | from the usage response's `enabled` |
| `omlx_usage_window_tokens` | `model`, `kind` = `prompt`\|`completion`\|`cached`, `window` | `prompt_tokens` **includes** `cached_tokens` (cached is a subset, not additive) |
| `omlx_usage_window_requests` | `model`, `window` | |
| `omlx_usage_window_timed_requests` | `model`, `window` | requests with timing data |
| `omlx_usage_window_seconds` | `model`, `kind` = `prefill`\|`generation`\|`request`, `window` | omitted for null speed fields |
| `omlx_usage_window_cache_efficiency` | `model`, `window` | `cached/prompt`; omitted when null |
| `omlx_usage_window_generation_tps` | `model`, `window` | `sum(output)/sum(generation seconds)`; omitted when null |
| `omlx_usage_window_prefill_tps` | `model`, `window` | omitted when null |

Null (or absent) upstream speed fields mean **the series is omitted**, not zero.

> ### ⚠️ Window metrics are gauges, not counters — never use `increase()`
>
> The window sums (e.g. the 90d totals) **shrink** as old hours roll off the rolling
> window. Counter semantics (monotonic) do not apply, so `increase()` / `rate()` over
> them produce garbage. Treat them as point-in-time window aggregates: graph them
> directly, diff them in PromQL across scrape-time offsets (e.g.
> `omlx_usage_window_requests - (omlx_usage_window_requests offset 1h)` for "requests in
> the last hour, approximately"), and build alerts on absolute levels.
> `increase()` belongs to the future all-time counters pinned via `--dump` (below).

## Schema pinning with `--dump`

The shapes of `/admin/api/stats`, `/admin/api/activity`, `/admin/api/status` and
`/admin/api/device-info` are **undocumented upstream** and are not guessed here: this
build polls stats/activity for availability gauges only. The code leaves a clearly
marked block, `TODO(pinned-cumulative-mapping)` in `main.go` (find it with
`rg pinned-cumulative-mapping`), where the pinned mapping
`stats?scope=alltime -> monotonic *_total counters` will go.

Workflow, run on the deployment host against the deployed build:

```sh
~/.local/bin/omlx-exporter --dump stats > stats.pin.json
# same for: activity, status, device-info, usage, today
```

With the key in the Keychain nothing else is needed. With the env-file store,
source it first (`set -a; . ~/.omlx/collector.env; set +a`). (Do not point
`OMLX_ADMIN_KEY_FILE` at `collector.env` — it is a shell-env file, not a bare
key; sourcing is the correct pattern for it.)

`--dump` prints raw pretty JSON and exits. Capture the bodies, confirm the cumulative
fields, implement the mapping in the TODO block, add the pinned shape to
`test/mock/main.go`, and assert the new `*_total` counter series in `test/smoke.sh`.

Inspect captures before sharing them: oMLX ≤ 0.8.2 embedded the main API key in
plaintext in `stats` responses (upstream `jundot/omlx` #5491, fixed in later
releases). The exporter itself never exposes response bodies.

## Development

```sh
gofmt -l . && go vet ./... && go test ./... && go build -o omlx-exporter .
./test/smoke.sh
```

`go test ./...` runs the unit tier (`main_test.go`); after intentional exposition
changes, regenerate the golden body with
`UPDATE_GOLDEN=gold.txt go test -run TestRenderGolden`.

`test/smoke.sh` runs the compiled exporter against a Go mock of the admin API
(loopback only, no network) and exits non-zero on any failure. Success contract: every
check line prefixed `ok:` (a `skip:` line appears when promtool isn't installed) and a
final `SMOKE TEST PASSED`; failures print `FAIL: <desc>` with the offending pattern.
If promtool is installed, the exposition is piped through `promtool check metrics`.

## Install (macOS, from a release)

One-time: store the main API key in the macOS Keychain (the exporter finds it
automatically; you'll be prompted for the key, and it never touches a file or git;
re-run the same command later to rotate it):

```sh
security add-generic-password -U -a "$USER" -s omlx-exporter -w
```

(Prefer a file? `mkdir -p ~/.omlx && umask 077`, then
`printf 'OMLX_ADMIN_KEY=%q\n' '<main-api-key>' > ~/.omlx/collector.env` — a useful
fallback for remote sessions, where an SSH-only login leaves the login keychain
locked.)

Then install from the latest GitHub release (needs the `gh` CLI logged in, since
the repo is private):

```sh
d=$(mktemp -d)
for f in common.sh install.sh; do
  gh api -H 'Accept: application/vnd.github.raw' \
    "repos/hsienchiaolee/omlx-exporter/contents/scripts/$f" >"$d/$f"
done
bash "$d/install.sh" --dry-run   # preview; drop --dry-run to install
```

`install.sh` picks the darwin binary for this Mac's arch, verifies the release's
SHA-256, installs to `~/.local/bin/omlx-exporter`, sets up the LaunchAgent, and
confirms `127.0.0.1:9101/metrics` answers. Re-run the same command to upgrade.
Add `--version v0.1.0` to pin a tag.

## Deploy from a clone (development)

For testing unreleased changes on the host: `./scripts/deploy.sh [--dry-run]`
builds the working tree (requires `go` on PATH, run from a git clone; build stamp
= git short SHA, `-dirty` when uncommitted), then runs the same install/launch
plumbing as `install.sh` (shared in `scripts/common.sh`): secret gate (accepts the
`omlx-exporter` Keychain item, or `~/.omlx/collector.env` mode 600 defining
`OMLX_ADMIN_KEY`), binary to `~/.local/bin`, LaunchAgent
`~/Library/LaunchAgents/com.local-llm.omlx-exporter.plist` (`KeepAlive`, logs
appended to `~/Library/Logs/omlx-exporter.log`; Keychain mode runs the binary
directly, file mode runs
`/bin/zsh -c 'set -a; . "$HOME/.omlx/collector.env"; set +a; exec "$HOME/.local/bin/omlx-exporter"'`
so the key never enters process args), `launchctl bootout`/`bootstrap`/`kickstart`,
then a scrape check.

Uninstall (both paths):

```sh
launchctl bootout gui/$(id -u)/com.local-llm.omlx-exporter
rm ~/Library/LaunchAgents/com.local-llm.omlx-exporter.plist ~/.local/bin/omlx-exporter
```

### Prometheus scrape config

```yaml
scrape_configs:
  - job_name: omlx
    scrape_timeout: 15s   # > exporter --timeout (10s) so a degraded upstream shows as omlx_target_up=0, not a scrape timeout
    static_configs:
      - targets: ["mac-host.local:9101"]   # the exporter host's LAN/VPN address
```

## Sample `/metrics` (against the mock)

```
omlx_collector_build_info{build="dev"} 1
omlx_target_up{target="usage-window"} 1
omlx_target_up{target="usage-today"} 1
omlx_target_up{target="stats-alltime"} 1
omlx_target_up{target="activity"} 1
omlx_usage_history_enabled 1
omlx_usage_window_requests{model="llama-3.1-70b",window="today"} 40
omlx_usage_window_requests{model="qwen3-32b \"special\"/slash",window="90d"} 60
omlx_usage_window_tokens{model="llama-3.1-70b",kind="cached",window="today"} 30000
omlx_usage_window_seconds{model="llama-3.1-70b",kind="generation",window="today"} 610.25
omlx_usage_window_generation_tps{model="llama-3.1-70b",window="today"} 16.386
# gpt-oss-20b has null speed fields upstream -> no seconds/tps/efficiency series
```

## Releases

CI (`.github/workflows/ci.yml`) runs the full gate — gofmt, vet, race-enabled unit
tests, build, and the loopback smoke test — on every push, PR, and `v*` tag (so
release candidates are tested). On any published GitHub release, including
prereleases, `.github/workflows/release.yml` builds macOS binaries for arm64 and
amd64 (build stamp = commit SHA) and uploads
`omlx-exporter_<tag>_darwin_<arch>.tar.gz` + `.sha256` assets to the release.

Cut a release by pushing a tag and publishing it, e.g.:

```sh
git tag v0.1.0-rc1 && git push origin v0.1.0-rc1
gh release create v0.1.0-rc1 --prerelease --generate-notes
```

## License

MIT — see [LICENSE](LICENSE).
