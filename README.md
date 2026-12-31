# omlx-exporter

A small single-binary Prometheus exporter for [oMLX](https://github.com/jundot/omlx), a
local LLM server on Apple Silicon. It runs next to oMLX, polls oMLX's admin API
(and its main-API status endpoint) over loopback, and exposes Prometheus text-format
metrics on `:9101/metrics`.

## Security posture

- **The main API key is required for `/admin/api/*`** (subkeys get 401). It is read from
  the `OMLX_ADMIN_KEY` env var, the macOS Keychain (generic password, service
  `omlx-exporter` by default, current user — auto-detected, no configuration), or a
  file path in `OMLX_ADMIN_KEY_FILE` (values from all sources are whitespace-trimmed).
  It is **never** accepted as a process arg and **never** logged.
- **Loopback-only polling:** the exporter refuses to start if `--omlx` points at a
  non-loopback host. The key only ever crosses the loopback interface.
- **Opt-in pricing is the only external egress.** `--prices openrouter` (off by
  default) polls a public, unauthenticated https endpoint on a day cadence;
  redirects are never followed, no credentials are ever sent, and the response
  is body-capped. With `--prices` unset the process makes zero non-loopback
  connections.
- **`/metrics` has no auth.** The private LAN/VPN is the access control; expose
  `:9101` only on trusted networks. `/metrics` itself contains no secrets (the smoke
  test asserts the key never appears in the body).
- Non-`/metrics` paths return 404. Fetch errors are logged to stderr (key redacted by
  construction — it is never interpolated into error messages).

## Configuration

| Flag                 | Default                 | Meaning                                                                                                                                                           |
|----------------------|-------------------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `--listen`           | `0.0.0.0:9101`          | address for `GET /metrics`                                                                                                                                        |
| `--omlx`             | `http://127.0.0.1:8000` | oMLX base URL — **must be loopback**                                                                                                                              |
| `--window`           | `90d`                   | usage range polled (`7d`, `30d`, `90d`); grammar `digits` + `m/h/d/w`; ranges outside upstream's set (`today`/`yesterday`/`7d`/`30d`/`90d`/`month`) return 422 (target shows down); `today` is reserved (the `range=today` scrape owns that label); becomes the `window` label |
| `--timeout`          | `10s`                   | per-scrape upstream fetch timeout                                                                                                                                 |
| `--keychain-service` | `omlx-exporter`         | macOS Keychain service name to read the main API key from                                                                                                         |
| `--prices`           | —                       | provider price poller — the **only external egress**, off by default: `openrouter`                                                                               |
| `--price-models`     | —                       | comma-separated price slugs to export (required with `--prices`); exact id match, so `:batch`/`:free` variants appear only when listed                           |
| `--prices-interval`  | `24h`                   | price refresh interval; failures retry on a bounded ladder (1m→5m→15m→1h), then the normal cycle resumes                                                         |
| `--dump`             | —                       | print raw pretty JSON for `usage\|today\|stats\|activity\|status\|server-info\|device-info` and exit                                                            |
| `--version`          | —                       | print version and exit: bare tag (`0.3.1`) for tagged builds, `0.3.1-3-gabc1234` between tags, `dev-<sha>` for stamped dev builds (`deploy.sh`), `dev-dev` from a plain `go build`                                  |

Non-secret settings can live in `~/.config/omlx-exporter/config.json`
(`$XDG_CONFIG_HOME` respected) instead of flags — `keychainService`, `omlx`,
`listen`, `window`, `timeout` (Go duration string), and the pricing keys
`prices`, `priceModels` (string array), `pricesInterval`:

```json
{
  "omlx": "http://127.0.0.1:8000",
  "window": "30d",
  "keychainService": "omlx-exporter",
  "prices": "openrouter",
  "priceModels": [
    "anthropic/claude-opus-5.5",
    "anthropic/claude-sonnet-5.5",
    "openai/gpt-6-sol",
    "openai/gpt-6-luna",
    "openai/gpt-6-astra",
    "qwen/qwen3.8-flash"
  ]
}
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
4. `GET /api/status` (main API, same bearer key; source of the oMLX version label)

## Metrics

Two kinds: `*_total` **counters** (monotonic cumulative totals — upstream
persists them in `~/.omlx/stats.json` with explicit clear controls, so treat
reset-on-restart as unproven; use `increase()`, safe under any reset)
and **gauges** (window aggregates and live state). Model IDs go in the `model`
label (backslash, quote, newline, and tab are escaped, CR is dropped — per the
exposition format); label `window` is `today` for the `range=today` response
and the `--window` value for the other. `{a,b}` in the Metric column lists
full names sharing the shown prefix/suffix (e.g.
`omlx_kv_cache_{hits,misses}_total` = `omlx_kv_cache_hits_total` and
`omlx_kv_cache_misses_total`).

| Metric                                                                                 | Labels                                                                      | Notes                                                                           |
|----------------------------------------------------------------------------------------|-----------------------------------------------------------------------------|---------------------------------------------------------------------------------|
| `omlx_collector_build_info`                                                            | `build`                                                                     | always 1; build = git short SHA at deploy time                                  |
| `omlx_target_up`                                                                       | `target` = `usage-window` \| `usage-today` \| `stats-alltime` \| `activity` \| `status` | 1 only on HTTP 200 **and** parseable JSON                             |
| `omlx_usage_history_enabled`                                                           | —                                                                           | from the usage response's `enabled`                                             |
| `omlx_usage_window_tokens`                                                             | `model`, `kind` = `prompt`\|`completion`\|`cached`, `window`                | `prompt_tokens` **includes** `cached_tokens` (cached is a subset, not additive) |
| `omlx_usage_window_requests`                                                           | `model`, `window`                                                           |                                                                                 |
| `omlx_usage_window_timed_requests`                                                     | `model`, `window`                                                           | requests with timing data                                                       |
| `omlx_usage_window_seconds`                                                            | `model`, `kind` = `prefill`\|`generation`\|`request`, `window`              | omitted for null speed fields                                                   |
| `omlx_usage_window_cache_efficiency`                                                   | `model`, `window`                                                           | `cached/prompt`; omitted when null                                              |
| `omlx_usage_window_generation_tps`                                                     | `model`, `window`                                                           | `sum(output)/sum(generation seconds)`; omitted when null                        |
| `omlx_usage_window_prefill_tps`                                                        | `model`, `window`                                                           | omitted when null                                                               |
| `omlx_requests_total`                                                                  | —                                                                           | counter: cumulative requests served (totals persist in oMLX; see Metrics)       |
| `omlx_tokens_total`                                                                    | `kind` = `prompt`\|`completion`\|`cached`                                   | counter: `prompt` includes `cached`; served = prompt+completion                 |
| `omlx_uptime_seconds`                                                                  | —                                                                           | seconds since oMLX server start; gauge, resets on restart                       |
| `omlx_avg_prefill_tps`, `omlx_avg_generation_tps`                                      | —                                                                           | lifetime means; gauges                                                          |
| `omlx_cache_efficiency`                                                                | —                                                                           | lifetime percent (`100*cached/prompt`); gauge                                   |
| `omlx_api_key_set`                                                                     | —                                                                           | 1 when oMLX has an API key configured                                           |
| `omlx_server_info`                                                                     | `version` (oMLX, from `/api/status`; omitted when the status target is down or the field is absent), `host`, `port`, `engine_*_version` | info metric, always 1                                                     |
| `omlx_kv_cache_{hits,misses,evictions,saves,loads,errors}_total`                       | `model`                                                                     | counters: KV-cache activity since server start                                  |
| `omlx_prefix_cache_{hits,misses}_total`, `omlx_prefix_tokens_saved_total`              | `model`                                                                     | counters; `tokens_saved` = prompt tokens not re-prefilled                       |
| `omlx_kv_cache_indexed_blocks`, `omlx_kv_cache_hot_bytes`, `omlx_kv_cache_hot_entries` | `model`                                                                     | KV-cache sizes; gauges                                                          |
| `omlx_kv_cache_disk_bytes`                                                             | `model`, `kind` = `used`\|`max`                                             | gauge                                                                           |
| `omlx_active_requests`, `omlx_waiting_requests`                                        | —                                                                           | queue depth across all models; gauges                                           |
| `omlx_model_loaded`                                                                    | `model`                                                                     | presence gauge: 1 per loaded model, no series when unloaded                     |
| `omlx_model_pinned`, `omlx_model_loading`                                              | `model`                                                                     | 0/1 gauges                                                                      |
| `omlx_model_memory_bytes`                                                              | `model`, `kind` = `actual`\|`estimated`                                     | gauge                                                                           |
| `omlx_model_requests`                                                                  | `model`, `kind` = `active`\|`waiting`                                       | gauge                                                                           |
| `omlx_model_idle_seconds`, `omlx_model_ttl_remaining_seconds`                          | `model`                                                                     | gauges; omitted when null (no TTL)                                              |
| `omlx_model_memory_pool_bytes`                                                         | `kind` = `used`\|`max`                                                      | oMLX model-memory pool; gauge                                                   |
| `omlx_memory_pressure_bytes`                                                           | `level` = `current`\|`soft`\|`hard`                                         | governor usage (`current`) and thresholds (`soft`/`hard`); gauge                |
| `omlx_memory_pressure_enabled`                                                         | —                                                                           | 0/1 gauge                                                                       |
| `omlx_memory_pressure`                                                                 | `level`                                                                     | info metric: the active level has value 1                                       |
| `omlx_price_usd_per_million_tokens`                                                    | `provider`, `model`, `direction` = `input`\|`cache_read`\|`cache_write`\|`output` | opt-in (`--prices`): provider list price; gauges; families absent when disabled |
| `omlx_price_last_refresh_timestamp_seconds`                                            | `provider`                                                                  | last successful price refresh; staleness = `time() - this`                      |

Null (or absent) upstream speed fields mean **the series is omitted**, not zero.

> ### ⚠️ Window metrics are gauges, not counters — never use `increase()`
>
> The window sums (e.g. the 90d totals) **shrink** as old hours roll off the rolling
> window. Counter semantics (monotonic) do not apply, so `increase()` / `rate()` over
> them produce garbage. Treat them as point-in-time window aggregates: graph them
> directly, diff them in PromQL across scrape-time offsets (e.g.
> `omlx_usage_window_requests - (omlx_usage_window_requests offset 1h)` for "requests in
> the last hour, approximately"), and build alerts on absolute levels.
> For monotonic series use the `*_total` counters in the table above.

## Pinned schemas and `--dump`

`/admin/api/stats`, `/admin/api/activity`, `/admin/api/server-info` and
`/admin/api/device-info` are **undocumented upstream**. The stats and activity
shapes are pinned from live captures (oMLX 0.8.x flat + the newer nested
envelope, 2026-12) and decoded in
`schemas.go`, with the counter/gauge classification rule stated there (a field
is exported as a counter only when captures prove it never decreases between
scrapes). `server-info` and `device-info` are capture-only: `--dump` records
their shape, the exporter does not decode them. `/api/status` is documented
upstream (statuslines/scripts polling endpoint); only its `version` field is
decoded (static identity string from `omlx/_version.py`, verified against
upstream source 2026-12). The documented usage endpoint
varies in the wild: the `models` field is decoded from both the documented map
form and the array-of-`{model_id}` form observed live.

After a major oMLX upgrade, re-capture to detect schema drift, on the
deployment host:

```sh
~/.local/bin/omlx-exporter --dump stats > stats.pin.json
# same for: activity, status, server-info, device-info, usage, today
```

With the key in the Keychain nothing else is needed. With the env-file store,
source it first (`set -a; . ~/.omlx/collector.env; set +a`). (Do not point
`OMLX_ADMIN_KEY_FILE` at `collector.env` — it is a shell-env file, not a bare
key; sourcing is the correct pattern for it.)

`--dump` prints raw pretty JSON and exits. When a capture shows drift, extend
the structs in `schemas.go`, update `test/mock/main.go` with the new pinned
shape, and assert the new series in `test/smoke.sh`.

Inspect captures before sharing them: oMLX ≤ 0.8.2 embedded the main API key in
plaintext in `stats` responses (upstream `jundot/omlx` #5491, fixed in later
releases). The exporter itself never exposes response bodies.

## Provider pricing (`--prices`, opt-in)

`--prices openrouter` exports provider list prices so the Grafana dashboard can
answer "what would this have cost on model X" with no hand-maintained price
tables. The pinned public endpoint is fetched unauthenticated (https, no
redirects, body-capped) at startup and every `--prices-interval` (default
`24h`); failures are logged, retried on a bounded ladder (1m→5m→15m→1h), and
visible as staleness in `omlx_price_last_refresh_timestamp_seconds` (both
price families are absent until the first successful fetch) — the
exporter keeps serving the last good snapshot, and with `--prices` unset it
makes zero non-loopback connections and exports no price families at all.
Only `--price-models` slugs are exported (exact id match: `:batch`/`:free`
variants appear only when listed; negative router meta-prices are skipped).
Not modelled: per-request long-context price tiers and non-token fees (minor
for typical workloads).

## Development

```sh
gofmt -l . && go vet ./... && golangci-lint run && go test ./... && go build -o omlx-exporter .
./test/smoke.sh
```

`golangci-lint` is a dev tool (not a module dependency): `.golangci.yml` pins
the style gate — line length 120 plus the standard linter set.

`go test ./...` runs the unit tier (`main_test.go`); after intentional exposition
changes, regenerate the golden body with
`UPDATE_GOLDEN=testdata/golden.txt go test -run TestRenderGolden` and review
its `git diff`.

`test/smoke.sh` runs the compiled exporter against a Go mock of the admin API
(loopback only, no network) and exits non-zero on any failure. Success contract: every
check line prefixed `ok:` (a `skip:` line appears when promtool isn't installed) and a
final `SMOKE TEST PASSED`; failures print `FAIL: <desc>` with the offending pattern.
If promtool is installed, the exposition is piped through `promtool check metrics`.

## Install (macOS)

One-time: store the main API key in the macOS Keychain (the exporter finds it
automatically; you'll be prompted for the key, and it never touches a file or git;
re-run the same command later to rotate it):

```sh
security add-generic-password -U -a "$USER" -s omlx-exporter -w
```

**Alternative: a key file.** This is the fallback for SSH sessions (an SSH-only
login leaves the login keychain locked):

```sh
mkdir -p ~/.omlx && umask 077
echo 'OMLX_ADMIN_KEY=<main-api-key>' > ~/.omlx/collector.env
```

`umask 077` creates it mode 600, which the installers require. If you prefer
keeping the key out of your shell history, create the file with an editor
containing the single line `OMLX_ADMIN_KEY=<main-api-key>`.

Pick one install path (both run the same exporter on `:9101`):

**Homebrew** — builds from source; `brew services` runs it at login:

```sh
brew tap hsienchiaolee/tap
brew install omlx-exporter
brew services start omlx-exporter
curl -s 127.0.0.1:9101/metrics | head
```

**Install script** — prebuilt binary from GitHub releases (checksum-verified)
plus its own LaunchAgent. Re-run any time to upgrade to the latest release;
add `--version v0.2.0` to pin:

```sh
d=$(mktemp -d)
base="https://raw.githubusercontent.com/hsienchiaolee/omlx-exporter/main/scripts"
curl -fsSL "$base/common.sh"  -o "$d/common.sh"
curl -fsSL "$base/install.sh" -o "$d/install.sh"
bash "$d/install.sh" --dry-run   # preview; drop --dry-run to install
```

`install.sh` picks the darwin binary for this Mac's arch, verifies the release's
SHA-256, installs to `~/.local/bin/omlx-exporter`, sets up the LaunchAgent, and
confirms `127.0.0.1:9101/metrics` answers.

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

## Grafana dashboard

`dashboards/omlx-analytics.json` — analytics built on oMLX's serving-statistics
tiles (plus Output Tokens), leading with an "Estimated API cost" table: each
row applies one allowlisted model's list prices to the whole workload, priced
by the exporter's opt-in `--prices` poll (rows are empty while it is
disabled). Counter
tiles show **All-Time** (the exporter counters: cumulative totals persisted by
oMLX) and **Range** (`increase()` over the Grafana time picker); the two speed
tiles show lifetime means (oMLX exposes only means).

Import via Dashboards → Import → upload the JSON (or file-provision it): panels
bind their datasource through the `DATA_SOURCE` dashboard variable, so the
file is self-contained and works without a default Prometheus datasource. Set
the time range to ≥ 7 days for the daily token-usage bars.
Regenerate after editing `dashboards/build_dashboard.py`
(`python3 dashboards/build_dashboard.py`, stdlib only).

## License

MIT — see [LICENSE](LICENSE).
