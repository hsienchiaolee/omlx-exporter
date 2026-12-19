# omlx-exporter

A small single-binary Prometheus exporter for [oMLX](https://github.com/jundot/omlx), a
local LLM server on Apple Silicon. It runs on the Mac Studio next to oMLX, polls oMLX's
admin API over loopback, and exposes Prometheus text-format metrics on `:9101/metrics`
for a Prometheus on the homelab network to scrape.

Go 1.22+, standard library only — no third-party dependencies.

## Why a separate exporter

oMLX's admin API (`/admin/api/*`) is a pull-based JSON API authenticated with the
**main API key**. Prometheus can't speak that protocol (bearer auth + JSON parsing), and
the main key must never be handed to a remote Prometheus. This exporter sits next to
oMLX, holds the key locally, and translates the admin API into a plain, unauthenticated
`GET /metrics` on the LAN.

## Security posture

- **The main API key is required for `/admin/api/*`** (subkeys get 401). It is read from
  the `OMLX_ADMIN_KEY` env var or a file path in `OMLX_ADMIN_KEY_FILE` (whitespace
  trimmed). It is **never** accepted as a process arg and **never** logged.
- **Loopback-only polling:** the exporter refuses to start if `--omlx` points at a
  non-loopback host. The key only ever crosses the loopback interface.
- **`/metrics` has no auth.** The private LAN/VPN is the access control; expose
  `:9101` only on trusted networks. `/metrics` itself contains no secrets (the smoke
  test asserts the key never appears in the body).
- Non-`/metrics` paths return 404. Fetch errors are logged to stderr (key redacted by
  construction — it is never interpolated into error messages).

### Ports

| Service | Port | Bind |
| --- | --- | --- |
| oMLX | 8000 | 127.0.0.1 (loopback) |
| macmon exporter | 9090 | LAN |
| **this exporter** | **9101** | `0.0.0.0` (LAN/VPN) by default |

## Configuration

| Flag | Default | Meaning |
| --- | --- | --- |
| `--listen` | `0.0.0.0:9101` | address for `GET /metrics` |
| `--omlx` | `http://127.0.0.1:8000` | oMLX base URL — **must be loopback** |
| `--window` | `90d` | usage range polled (`24h`, `7d`, `90d`); grammar `digits` + `m/h/d/w`; `today` is reserved (the `range=today` scrape owns that label); becomes the `window` label |
| `--timeout` | `10s` | per-scrape upstream fetch timeout |
| `--dump` | — | print raw pretty JSON for `usage\|today\|stats\|activity\|status\|device-info` and exit |

Key: env `OMLX_ADMIN_KEY`, or env `OMLX_ADMIN_KEY_FILE` pointing at a file (chmod 600)
whose trimmed contents are the bare key. If both are set, `OMLX_ADMIN_KEY` wins when
non-empty. Redirects are followed only while every hop stays loopback; a redirect
off-loopback is not followed (the target reports down).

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

Workflow, run on the Studio against the deployed build:

```sh
set -a; . ~/.omlx/collector.env; set +a
~/.local/bin/omlx-exporter --dump stats > stats.pin.json
# same for: activity, status, device-info, usage, today
```

(Do not point `OMLX_ADMIN_KEY_FILE` at `collector.env` — it is a shell-env file, not a
bare key; sourcing it is the correct pattern, as the LaunchAgent does.)

`--dump` prints raw pretty JSON and exits. Capture the bodies, confirm the cumulative
fields, implement the mapping in the TODO block, add the pinned shape to
`test/mock/main.go`, and assert the new `*_total` counter series in `test/smoke.sh`.

## Development

```sh
gofmt -l . && go vet ./... && go test ./... && go build -o omlx-exporter .
```

### Unit tests

`main_test.go` uses `net/http/httptest` (stdlib) against a loopback mock server: label
escaping, validator gates, key resolution, scrape/target semantics, off-loopback
redirect refusal, body cap, and a golden text-format-0.0.4 body pinned against a raw
JSON fixture. The fixture bodies are raw string literals, deliberately not built from
the exporter's Go types. (`UPDATE_GOLDEN=gold.txt go test -run TestRenderGolden`
regenerates the golden after intentional exposition changes.)

### Mock + smoke test (loopback only, no network)

`test/mock/main.go` is a Go mock of the admin API on `127.0.0.1:18000` (key:
`test-admin-key`) serving the documented usage shapes — including a model with **null
speed fields** (`gpt-oss-20b`) and a model ID containing **quotes and a slash**
(`qwen3-32b "special"/slash`) — plus placeholder bodies for the undocumented endpoints.
`MOCK_PORT` and `MOCK_EMPTY_MODELS=1` adjust it for edge-case runs.

`test/smoke.sh` builds, starts the mock and the exporter
(`--omlx http://127.0.0.1:18000 --listen 127.0.0.1:19101`), then verifies every
expectation and exits non-zero on any failure:

```sh
./test/smoke.sh
```

Expected output: sections `== build ==`, `== start mock + exporter ==`,
`== verify /metrics ==`, `== guardrails ==`, `== empty model map exposition ==`,
`== --dump ==`, `== promtool (optional) ==`; every check line prefixed `ok:` (a `skip:`
line appears when promtool isn't installed), and the final line `SMOKE TEST PASSED`.
Checks cover: per-family series across both windows and all kinds; null-field
omission; label escaping and round-trip of the quoted/slash model ID; absence of
`*_total` names and of the admin key; 404 and 401 handling (all `target_up=0`, key
never logged); the guardrails (non-loopback `--omlx`, userinfo, reserved/bad
`--window`, bad `--dump`); empty model-map exposition; all six `--dump` modes as valid
JSON, with `usage`/`today` echoing the expected `range`. Failures print `FAIL: <desc>`
with the offending pattern to stderr and exit non-zero; startup failures also dump the
exporter/mock log tail.

If the Prometheus tooling is installed, the smoke test automatically pipes the body
through `promtool check metrics`.

## Deploy (on the Mac Studio, from a clone of this repo)

Requires `go` on PATH, and run from a git clone (the build stamp uses `git rev-parse`).
The operator first creates the secret file (the key never enters git):

```sh
mkdir -p ~/.omlx && umask 077
printf 'OMLX_ADMIN_KEY=%q\n' '<main-api-key>' > ~/.omlx/collector.env
```

Then:

```sh
./scripts/deploy.sh --dry-run   # prints everything it would do, changes nothing
./scripts/deploy.sh             # install
```

`deploy.sh`:

1. Refuses to install unless `~/.omlx/collector.env` exists, is mode **600**, and
   defines `OMLX_ADMIN_KEY`.
2. Builds to `~/.local/bin/omlx-exporter` with
   `-ldflags "-X main.build=$(git rev-parse --short HEAD)"`, appending `-dirty` when
   the tree has uncommitted changes.
3. Writes the LaunchAgent `~/Library/LaunchAgents/com.local-llm.omlx-exporter.plist`:
   `KeepAlive`, stdout/stderr appended to `~/Library/Logs/omlx-exporter.log`, program:
   `/bin/zsh -c 'set -a; . "$HOME/.omlx/collector.env"; set +a; exec "$HOME/.local/bin/omlx-exporter"'`
   (env file loaded inside zsh, so the key never appears in process args), then
   `launchctl bootout`/`bootstrap`/`kickstart`.
4. Bootstraps, waits, then curls `127.0.0.1:9101/metrics` and prints the first lines.

Uninstall:

```sh
launchctl bootout gui/$(id -u)/com.local-llm.omlx-exporter
rm ~/Library/LaunchAgents/com.local-llm.omlx-exporter.plist ~/.local/bin/omlx-exporter
```

### Prometheus scrape config (homelab machine)

```yaml
scrape_configs:
  - job_name: omlx
    scrape_timeout: 15s   # > exporter --timeout (10s) so a degraded upstream shows as omlx_target_up=0, not a scrape timeout
    static_configs:
      - targets: ["studio.local:9101"]   # whatever name routes to the Studio's LAN/VPN address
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

## Repository layout

```
main.go             exporter (single file, stdlib only)
main_test.go        unit tests (httptest; golden exposition body)
go.mod
test/mock/main.go   Go mock of the admin API on 127.0.0.1:18000
test/jsoncheck/main.go  tiny JSON validator used by the smoke test
test/smoke.sh       build + loopback smoke test
scripts/deploy.sh   Studio deploy: build, LaunchAgent, verify (--dry-run supported)
```

## License

MIT (project owner's choice; add a LICENSE file before publishing).
