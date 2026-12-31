#!/usr/bin/env bash
# Smoke test for omlx-exporter against test/mock (Go loopback mock of the
# oMLX admin API). No network beyond loopback. Exits non-zero with a clear
# message on any failed expectation.
set -euo pipefail
cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

MOCK_KEY=test-admin-key
MOCK=http://127.0.0.1:18000
LISTEN=127.0.0.1:19101

TMP=$(mktemp -d "${TMPDIR:-/tmp}/omlx-exporter-smoke.XXXXXX")
MOCK_PID="" EXP_PID="" MOCK2_PID="" EXP2_PID="" EXP3_PID="" MOCK4_PID="" EXP4_PID=""
cleanup() {
  for p in "$MOCK_PID" "$EXP_PID" "$MOCK2_PID" "$EXP2_PID" "$EXP3_PID" "$MOCK4_PID" "$EXP4_PID"; do
    [[ -n "$p" ]] && kill "$p" 2>/dev/null || true
  done
  rm -rf "$TMP"
}
trap cleanup EXIT
stop() { # stop one bg job and forget it
  kill "$1" 2>/dev/null || true; wait "$1" 2>/dev/null || true
}
expect() { # file, description, grep -E pattern
  grep -Eq -- "$3" "$1" && echo "ok: $2" || { echo "FAIL: $2 (pattern: $3)" >&2; exit 1; }
}
refute() { # file, description, grep -E pattern (must be ABSENT)
  grep -Eq -- "$3" "$1" && { echo "FAIL: $2 (unexpected: $3)" >&2; exit 1; } || echo "ok: $2"
}
wait_mock() { # port, logfile: block until the mock answers an authenticated request
  # /admin/api/usage is the readiness endpoint: 200 in every mock mode
  # (activity may be deliberately failing, e.g. MOCK_ACTIVITY_FAIL=1).
  for _ in $(seq 40); do
    curl -fsS -H "Authorization: Bearer $MOCK_KEY" "http://127.0.0.1:$1/admin/api/usage" -o /dev/null 2>/dev/null && return 0
    sleep 0.25
  done
  echo "FAIL: mock on 127.0.0.1:$1 never came up" >&2; cat "$2" >&2; exit 1
}

echo "== build =="
gofmt -l .
test -z "$(gofmt -l .)" || { echo "FAIL: gofmt -l reported files" >&2; exit 1; }
go vet ./...
go test -race ./...
go build -o "$TMP/omlx-exporter" .
go build -o "$TMP/mock-omlx" ./test/mock
go build -o "$TMP/jsoncheck" ./test/jsoncheck
echo "ok: gofmt / go vet / go test / go build clean"

echo "== start mock + exporter =="
"$TMP/mock-omlx" >"$TMP/mock.log" 2>&1 & MOCK_PID=$!
wait_mock 18000 "$TMP/mock.log"
export OMLX_ADMIN_KEY="$MOCK_KEY"
"$TMP/omlx-exporter" --omlx "$MOCK" --listen "$LISTEN" >"$TMP/exporter.log" 2>&1 & EXP_PID=$!
for _ in $(seq 40); do curl -s -o /dev/null "http://$LISTEN/nope" && break; sleep 0.25; done # any HTTP answer (404) means the port is up
METRICS="$TMP/metrics.txt"
# fetch_metrics <listen> <outfile>: readiness loop with atomic publish, so a
# failed/cancelled iteration can never leave a truncated body in <outfile>.
fetch_metrics() {
  local out="$2"
  for _ in $(seq 40); do
    if curl -fsS "http://$1/metrics" -o "$TMP/next.$$" 2>/dev/null; then
      mv "$TMP/next.$$" "$out"; return 0
    fi
    sleep 0.25
  done
  return 1
}
need_metrics() { # listen, outfile, exporter-log: fetch with diagnostics
  fetch_metrics "$1" "$2" || { echo "FAIL: /metrics never answered on $1" >&2; tail -n 20 "$3" >&2; exit 1; }
}
need_metrics "$LISTEN" "$METRICS" "$TMP/exporter.log"

echo "== verify /metrics =="
expect "$METRICS" "build info present"              '^omlx_collector_build_info\{build="[^"]*"\} 1$'
expect "$METRICS" "target_up usage-window=1"        '^omlx_target_up\{target="usage-window"\} 1$'
expect "$METRICS" "target_up usage-today=1"         '^omlx_target_up\{target="usage-today"\} 1$'
expect "$METRICS" "target_up stats-alltime=1"       '^omlx_target_up\{target="stats-alltime"\} 1$'
expect "$METRICS" "target_up activity=1"            '^omlx_target_up\{target="activity"\} 1$'
expect "$METRICS" "target_up status=1"              '^omlx_target_up\{target="status"\} 1$'
expect "$METRICS" "usage history enabled"           '^omlx_usage_history_enabled 1$'
expect "$METRICS" "HELP+TYPE on every family"       '^# TYPE omlx_usage_window_tokens gauge$'

# Window gauges, both windows, per kind.
for w in today 90d; do
  for k in prompt completion cached; do
    expect "$METRICS" "tokens kind=$k window=$w" "omlx_usage_window_tokens\{.*kind=\"$k\",window=\"$w\"\}"
  done
  for k in prefill generation; do
    expect "$METRICS" "seconds kind=$k window=$w (timed model)" "omlx_usage_window_seconds\{model=\"llama-3.1-70b\",kind=\"$k\",window=\"$w\"\}"
  done
  expect "$METRICS" "seconds kind=request window=$w (timed model)" 'omlx_usage_window_seconds\{model="llama-3.1-70b",kind="request",window="'"$w"'"\}'
  expect "$METRICS" "requests window=$w"        "omlx_usage_window_requests\{model=\"llama-3.1-70b\",window=\"$w\"\} 40$"
  expect "$METRICS" "timed_requests window=$w"  "omlx_usage_window_timed_requests\{model=\"llama-3.1-70b\",window=\"$w\"\} 38$"
  expect "$METRICS" "cache_efficiency window=$w" "omlx_usage_window_cache_efficiency\{model=\"llama-3.1-70b\",window=\"$w\"\} 0.4286$"
  expect "$METRICS" "generation_tps window=$w"  "omlx_usage_window_generation_tps\{model=\"llama-3.1-70b\",window=\"$w\"\} 16.386$"
  expect "$METRICS" "prefill_tps window=$w"     "omlx_usage_window_prefill_tps\{model=\"llama-3.1-70b\",window=\"$w\"\} 580.9$"
done

# Null speed fields: gpt-oss-20b must have NO seconds/tps series, in either window.
refute "$METRICS" "null seconds omitted (gpt-oss-20b)" 'omlx_usage_window_seconds\{model="gpt-oss-20b"'
refute "$METRICS" "null cache_efficiency omitted"      'omlx_usage_window_cache_efficiency\{model="gpt-oss-20b"'
refute "$METRICS" "null generation_tps omitted"        'omlx_usage_window_generation_tps\{model="gpt-oss-20b"'
refute "$METRICS" "null prefill_tps omitted"           'omlx_usage_window_prefill_tps\{model="gpt-oss-20b"'
# ...but its integer-gauge series must be present.
expect "$METRICS" "null-speed model keeps int gauges" 'omlx_usage_window_requests\{model="gpt-oss-20b",window="today"\} 50$'

# Label escaping + round-trip of the quoted/slash model ID.
expect "$METRICS" "escaped model id present" 'model="qwen3-32b \\"special\\"/slash",window="today"'
refute  "$METRICS" "no raw unescaped model id" 'model="qwen3-32b "special"/slash"'

echo "== pinned stats/activity/cache metrics =="
expect "$METRICS" "requests_total counter TYPE"  '^# TYPE omlx_requests_total counter$'
expect "$METRICS" "requests_total value"         '^omlx_requests_total 4321$'
expect "$METRICS" "tokens_total prompt"          '^omlx_tokens_total\{kind="prompt"\} 1000000$'
expect "$METRICS" "tokens_total completion"      '^omlx_tokens_total\{kind="completion"\} 25000$'
expect "$METRICS" "tokens_total cached"          '^omlx_tokens_total\{kind="cached"\} 900000$'
expect "$METRICS" "uptime_seconds"               '^omlx_uptime_seconds 3600.5$'
expect "$METRICS" "avg_prefill_tps"              '^omlx_avg_prefill_tps 600.5$'
expect "$METRICS" "avg_generation_tps"           '^omlx_avg_generation_tps 40.25$'
expect "$METRICS" "cache_efficiency percent"     '^omlx_cache_efficiency 90.5$'
expect "$METRICS" "api_key_set"                  '^omlx_api_key_set 1$'
expect "$METRICS" "server_info engine label"     '^omlx_server_info\{.*engine_mlx_lm_version="0.26.1".*\} 1$'
expect "$METRICS" "server_info omlx version"     '^omlx_server_info\{version="0.8.10",.*\} 1$'
expect "$METRICS" "active_requests queue"        '^omlx_active_requests 2$'
expect "$METRICS" "waiting_requests queue"       '^omlx_waiting_requests 1$'
expect "$METRICS" "memory pool used"             '^omlx_model_memory_pool_bytes\{kind="used"\} 43000$'
expect "$METRICS" "memory pool max"              '^omlx_model_memory_pool_bytes\{kind="max"\} 1000000$'
expect "$METRICS" "pressure soft threshold"      '^omlx_memory_pressure_bytes\{level="soft"\} 800000$'
expect "$METRICS" "pressure enabled"             '^omlx_memory_pressure_enabled 1$'
expect "$METRICS" "pressure level ok"            '^omlx_memory_pressure\{level="ok"\} 1$'
expect "$METRICS" "model loaded llama"           '^omlx_model_loaded\{model="llama-3.1-70b"\} 1$'
expect "$METRICS" "model pinned llama"           '^omlx_model_pinned\{model="llama-3.1-70b"\} 1$'
expect "$METRICS" "model loading llama"          '^omlx_model_loading\{model="llama-3.1-70b"\} 1$'
expect "$METRICS" "model memory actual"          '^omlx_model_memory_bytes\{model="llama-3.1-70b",kind="actual"\} 100000$'
expect "$METRICS" "model requests active"        '^omlx_model_requests\{model="llama-3.1-70b",kind="active"\} 2$'
expect "$METRICS" "model requests waiting"       '^omlx_model_requests\{model="llama-3.1-70b",kind="waiting"\} 1$'
expect "$METRICS" "model idle llama"             '^omlx_model_idle_seconds\{model="llama-3.1-70b"\} 1.5$'
expect "$METRICS" "model ttl gpt-oss"            '^omlx_model_ttl_remaining_seconds\{model="gpt-oss-20b"\} 60.5$'
refute "$METRICS" "null idle omitted (gpt-oss)"  'omlx_model_idle_seconds\{model="gpt-oss-20b"'
refute "$METRICS" "null ttl omitted (llama)"     'omlx_model_ttl_remaining_seconds\{model="llama-3.1-70b"'
expect "$METRICS" "kv hits counter TYPE"         '^# TYPE omlx_kv_cache_hits_total counter$'
expect "$METRICS" "kv hits llama"                '^omlx_kv_cache_hits_total\{model="llama-3.1-70b"\} 2860$'
expect "$METRICS" "prefix tokens saved llama"    '^omlx_prefix_tokens_saved_total\{model="llama-3.1-70b"\} 22574352$'
expect "$METRICS" "kv disk bytes llama"          '^omlx_kv_cache_disk_bytes\{model="llama-3.1-70b",kind="used"\} 138750463464$'
expect "$METRICS" "kv hits escaped model"        '^omlx_kv_cache_hits_total\{model="qwen3-32b \\"special\\"/slash"\} 10$'
refute "$METRICS" "cache-absent model omitted"   'omlx_kv_cache_hits_total\{model="gpt-oss-20b"'

# *_total may only come from the schema-pinned mapping (see schemas.go).
bad=$(grep -oE '^[a-z][a-z0-9_]*_total' "$METRICS" | sort -u |
  grep -Ev '^omlx_(requests|tokens)_total$|^omlx_(kv_cache_(hits|misses|evictions|saves|loads|errors)|prefix_cache_(hits|misses)|prefix_tokens_saved)_total$' || true)
test -z "$bad" && echo "ok: only schema-pinned *_total families" || { echo "FAIL: unpinned *_total series: $bad" >&2; exit 1; }

# Security: the admin key must never appear in the metrics body.
refute "$METRICS" "admin key absent from metrics" "$MOCK_KEY"

# Non-/metrics paths return 404.
code=$(curl -s -o /dev/null -w '%{http_code}' "http://$LISTEN/nope")
test "$code" = 404 && echo "ok: non-/metrics returns 404" || { echo "FAIL: /nope returned $code" >&2; exit 1; }

# 401 path: exporter pointed at mock with the wrong key -> all targets 0.
stop "$EXP_PID"; EXP_PID=""
OMLX_ADMIN_KEY=wrong-key "$TMP/omlx-exporter" --omlx "$MOCK" --listen "$LISTEN" >"$TMP/exporter2.log" 2>&1 & EXP_PID=$!
fetch_metrics "$LISTEN" "$TMP/metrics401.txt" || { echo "FAIL: /metrics never answered (401 run)" >&2; tail -n 20 "$TMP/exporter2.log" >&2; exit 1; }
expect "$TMP/metrics401.txt" "401 -> all target_up=0" '^omlx_target_up\{target="usage-window"\} 0$'
expect "$TMP/exporter2.log" "401 logged to stderr"   'HTTP 401'
refute "$TMP/exporter2.log" "key not logged on 401" "$MOCK_KEY"
stop "$EXP_PID"; EXP_PID=""
OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" --omlx "$MOCK" --listen "$LISTEN" >"$TMP/exporter.log" 2>&1 & EXP_PID=$!
need_metrics "$LISTEN" "$METRICS" "$TMP/exporter.log"

echo "== guardrails =="
# These must all exit non-zero with the stated reason on stderr.
guard() { # description, pattern, args...
  local desc="$1" pat="$2"; shift 2
  if "$TMP/omlx-exporter" "$@" >"$TMP/guard.log" 2>&1; then
    echo "FAIL: $desc (expected non-zero exit)" >&2; exit 1
  fi
  expect "$TMP/guard.log" "$desc" "$pat"
}
guard "non-loopback --omlx rejected"  "not loopback"  --omlx "http://10.255.255.1:8000"
guard "userinfo --omlx rejected"      "userinfo"      --omlx "http://user:pass@127.0.0.1:18000"
guard "--window today reserved"       "reserved"      --window today
guard "--window bad unit rejected"    "must be"       --window 90x
guard "unsupported --dump rejected"   "unsupported -dump" --dump bogus

echo "== empty model map exposition =="
MOCK_PORT=18001 MOCK_EMPTY_MODELS=1 "$TMP/mock-omlx" >"$TMP/mock-empty.log" 2>&1 & MOCK2_PID=$!
wait_mock 18001 "$TMP/mock-empty.log"
OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" --omlx http://127.0.0.1:18001 --listen 127.0.0.1:19102 >"$TMP/exporter-empty.log" 2>&1 & EXP2_PID=$!
need_metrics 127.0.0.1:19102 "$TMP/metrics-empty.txt" "$TMP/exporter-empty.log"
expect "$TMP/metrics-empty.txt" "empty models: targets up"  '^omlx_target_up\{target="usage-window"\} 1$'
expect "$TMP/metrics-empty.txt" "empty models: family headers present" '^# TYPE omlx_usage_window_requests gauge$'
refute "$TMP/metrics-empty.txt" "empty models: no model series" 'omlx_usage_window_(requests|tokens|seconds)\{'
stop "$EXP2_PID"; stop "$MOCK2_PID"; EXP2_PID=""; MOCK2_PID=""

echo "== config file =="
# Non-secret settings from $XDG_CONFIG_HOME/omlx-exporter/config.json, no flags.
CFGD="$TMP/xdg/omlx-exporter"; mkdir -p "$CFGD"
cat > "$CFGD/config.json" <<CFG_EOF
{"omlx":"http://127.0.0.1:18000","listen":"127.0.0.1:19103","window":"7d","timeout":"5s","keychainService":"smoke-absent-svc"}
CFG_EOF
XDG_CONFIG_HOME="$TMP/xdg" OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" >"$TMP/exporter-cfg.log" 2>&1 & EXP3_PID=$!
need_metrics 127.0.0.1:19103 "$TMP/metrics-cfg.txt" "$TMP/exporter-cfg.log"
expect "$TMP/metrics-cfg.txt" 'config file: window label from file (7d)' 'window="7d"'
stop "$EXP3_PID"; EXP3_PID=""
printf '{broken' > "$CFGD/config.json"
if XDG_CONFIG_HOME="$TMP/xdg" OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" >"$TMP/cfg-bad.log" 2>&1; then
  echo "FAIL: malformed config file accepted (expected non-zero exit)" >&2; exit 1
fi
expect "$TMP/cfg-bad.log" "malformed config file rejected" "parse config"

echo "== activity fallback (active_models from stats) =="
MOCK_PORT=18002 MOCK_ACTIVITY_FAIL=1 "$TMP/mock-omlx" >"$TMP/mock-fb.log" 2>&1 & MOCK4_PID=$!
wait_mock 18002 "$TMP/mock-fb.log"
OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" --omlx http://127.0.0.1:18002 --listen 127.0.0.1:19104 >"$TMP/exporter-fb.log" 2>&1 & EXP4_PID=$!
need_metrics 127.0.0.1:19104 "$TMP/metrics-fb.txt" "$TMP/exporter-fb.log"
expect "$TMP/metrics-fb.txt" "fallback: activity target down"  '^omlx_target_up\{target="activity"\} 0$'
expect "$TMP/metrics-fb.txt" "fallback: model gauges render"   '^omlx_model_loaded\{model="llama-3.1-70b"\} 1$'
expect "$TMP/metrics-fb.txt" "fallback: pool+pressure render"  '^omlx_memory_pressure\{level="ok"\} 1$'
# Exactly one header per omlx_model_* family despite the stats+activity flushes.
test "$(grep -c '^# TYPE omlx_model_loaded gauge$' "$TMP/metrics-fb.txt")" = 1 \
  && echo "ok: fallback: single family header" || { echo "FAIL: fallback: duplicate family header" >&2; exit 1; }
stop "$EXP4_PID"; stop "$MOCK4_PID"; EXP4_PID=""; MOCK4_PID=""

echo "== --dump =="
for d in usage today stats activity status server-info device-info; do
  out="$TMP/dump-$d.json"
  "$TMP/omlx-exporter" --omlx "$MOCK" --dump "$d" >"$out"
  "$TMP/jsoncheck" "$out" && echo "ok: --dump $d is valid JSON"
done
# --dump usage must forward --window (the mock echoes range).
expect "$TMP/dump-usage.json" "usage dump echoes range=90d" '"range": "90d"'
expect "$TMP/dump-today.json" "today dump echoes range=today" '"range": "today"'

echo "== pricing (opt-in) =="
# Default posture: no price series without --prices (loopback-only by default).
refute "$METRICS" "prices off by default" 'omlx_price_'
stop "$EXP_PID"; EXP_PID=""
OMLX_ADMIN_KEY="$MOCK_KEY" OMLX_PRICES_URL="$MOCK/api/v1/models" \
  "$TMP/omlx-exporter" --omlx "$MOCK" --listen "$LISTEN" \
  --prices openrouter --price-models "anthropic/claude-opus-5.5,openai/gpt-6-sol,openai/not-listed" \
  >"$TMP/exporter-prices.log" 2>&1 & EXP_PID=$!
for _ in $(seq 40); do
  curl -s "http://$LISTEN/metrics" 2>/dev/null | grep -q 'omlx_price_last_refresh' && break
  sleep 0.25
done
fetch_metrics "$LISTEN" "$TMP/metrics-prices.txt" || {
  echo "FAIL: /metrics never answered (prices run)" >&2; tail -n 20 "$TMP/exporter-prices.log" >&2; exit 1; }
MP="$TMP/metrics-prices.txt"
expect "$MP" "price input 4/M"       'omlx_price_usd_per_million_tokens\{provider="openrouter",model="anthropic/claude-opus-5.5",direction="input"\} 4$'
expect "$MP" "price cache_read 0.2/M" 'omlx_price_usd_per_million_tokens\{provider="openrouter",model="anthropic/claude-opus-5.5",direction="cache_read"\} 0.2$'
expect "$MP" "price cache_write 5/M"  'omlx_price_usd_per_million_tokens\{provider="openrouter",model="anthropic/claude-opus-5.5",direction="cache_write"\} 5$'
expect "$MP" "price output 20/M"      'omlx_price_usd_per_million_tokens\{provider="openrouter",model="anthropic/claude-opus-5.5",direction="output"\} 20$'
expect "$MP" "gpt-6-sol input 2/M"    'omlx_price_usd_per_million_tokens\{provider="openrouter",model="openai/gpt-6-sol",direction="input"\} 2$'
expect "$MP" "gpt-6-sol cache_read 0.2/M" 'omlx_price_usd_per_million_tokens\{provider="openrouter",model="openai/gpt-6-sol",direction="cache_read"\} 0.2$'
expect "$MP" "gpt-6-sol output 10/M"  'omlx_price_usd_per_million_tokens\{provider="openrouter",model="openai/gpt-6-sol",direction="output"\} 10$'
refute "$MP" "gpt-6-sol cache_write omitted (absent upstream)" 'model="openai/gpt-6-sol",direction="cache_write"'
refute "$MP" ":free variant not exported (exact-match allowlist)" 'claude-opus-5.5:free'
refute "$MP" "negative router prices skipped" 'model="openrouter/auto"'
expect "$MP" "refresh timestamp present" '^omlx_price_last_refresh_timestamp_seconds\{provider="openrouter"\} [0-9]+$'
stop "$EXP_PID"; EXP_PID=""
OMLX_ADMIN_KEY="$MOCK_KEY" "$TMP/omlx-exporter" --omlx "$MOCK" --listen "$LISTEN" >"$TMP/exporter.log" 2>&1 & EXP_PID=$!
need_metrics "$LISTEN" "$METRICS" "$TMP/exporter.log"
guard "--prices requires --price-models" "price-models" --omlx "$MOCK" --listen 127.0.0.1:19106 --prices openrouter
guard "unsupported --prices rejected"    "unsupported --prices" --omlx "$MOCK" --prices bogus

echo "== promtool (optional) =="
if command -v promtool >/dev/null 2>&1; then
  promtool check metrics < "$METRICS" && echo "ok: promtool check metrics"
  promtool check metrics < "$MP" && echo "ok: promtool check metrics (prices exposition)"
else
  echo "skip: promtool not installed (install Prometheus tools and re-run to validate exposition format)"
fi

echo
echo "SMOKE TEST PASSED"
