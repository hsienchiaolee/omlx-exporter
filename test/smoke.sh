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
MOCK_PID="" EXP_PID="" MOCK2_PID="" EXP2_PID=""
cleanup() {
  for p in "$MOCK_PID" "$EXP_PID" "$MOCK2_PID" "$EXP2_PID"; do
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
  for _ in $(seq 40); do
    curl -fsS -H "Authorization: Bearer $MOCK_KEY" "http://127.0.0.1:$1/admin/api/activity" -o /dev/null 2>/dev/null && return 0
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

# Security: the admin key must never appear in the metrics body.
refute "$METRICS" "admin key absent from metrics" "$MOCK_KEY"

# Window metrics must be gauges: no *_total counter names anywhere.
refute "$METRICS" "no *_total counter series" '_total'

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

echo "== --dump =="
for d in usage today stats activity server-info device-info; do
  out="$TMP/dump-$d.json"
  "$TMP/omlx-exporter" --omlx "$MOCK" --dump "$d" >"$out"
  "$TMP/jsoncheck" "$out" && echo "ok: --dump $d is valid JSON"
done
# --dump usage must forward --window (the mock echoes range).
expect "$TMP/dump-usage.json" "usage dump echoes range=90d" '"range": "90d"'
expect "$TMP/dump-today.json" "today dump echoes range=today" '"range": "today"'

echo "== promtool (optional) =="
if command -v promtool >/dev/null 2>&1; then
  promtool check metrics < "$METRICS" && echo "ok: promtool check metrics"
else
  echo "skip: promtool not installed (install Prometheus tools and re-run to validate exposition format)"
fi

echo
echo "SMOKE TEST PASSED"
