package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// golden is the exact expected /metrics body for TestRenderGolden (text
// format 0.0.4 exposition pinned against the fixed fixture below).
const golden = `# HELP omlx_collector_build_info Build identifier of this omlx-exporter instance.
# TYPE omlx_collector_build_info gauge
omlx_collector_build_info{build="dev"} 1
# HELP omlx_target_up 1 when the oMLX admin API target returned HTTP 200 with parseable JSON.
# TYPE omlx_target_up gauge
omlx_target_up{target="usage-window"} 1
omlx_target_up{target="usage-today"} 1
omlx_target_up{target="stats-alltime"} 1
omlx_target_up{target="activity"} 1
# HELP omlx_usage_history_enabled oMLX usage history enabled flag (from the usage response).
# TYPE omlx_usage_history_enabled gauge
omlx_usage_history_enabled 1
# HELP omlx_usage_window_requests Requests in the window per model. GAUGE: rolling-window sums shrink; never use increase().
# TYPE omlx_usage_window_requests gauge
# HELP omlx_usage_window_timed_requests Requests with timing data in the window per model. GAUGE: rolling-window sums shrink; never use increase().
# TYPE omlx_usage_window_timed_requests gauge
# HELP omlx_usage_window_cache_efficiency cached_tokens/prompt_tokens in the window per model. GAUGE: rolling-window ratio; never use increase().
# TYPE omlx_usage_window_cache_efficiency gauge
# HELP omlx_usage_window_generation_tps sum(completion tokens)/sum(generation seconds) in the window per model. GAUGE: window mean; never use increase().
# TYPE omlx_usage_window_generation_tps gauge
# HELP omlx_usage_window_prefill_tps sum(prompt tokens)/sum(prefill seconds) in the window per model. GAUGE: window mean; never use increase().
# TYPE omlx_usage_window_prefill_tps gauge
# HELP omlx_usage_window_tokens Tokens in the window per model and kind (prompt includes cached; cached is a subset). GAUGE: rolling-window sums shrink; never use increase().
# TYPE omlx_usage_window_tokens gauge
# HELP omlx_usage_window_seconds Seconds in the window per model and kind (prefill|generation|request). GAUGE: rolling-window sums shrink; never use increase().
# TYPE omlx_usage_window_seconds gauge
omlx_usage_window_requests{model="m-null",window="today"} 1
omlx_usage_window_requests{model="q \"x\"/y",window="today"} 7
omlx_usage_window_requests{model="m-null",window="90d"} 1
omlx_usage_window_requests{model="q \"x\"/y",window="90d"} 7
omlx_usage_window_timed_requests{model="m-null",window="today"} 0
omlx_usage_window_timed_requests{model="q \"x\"/y",window="today"} 6
omlx_usage_window_timed_requests{model="m-null",window="90d"} 0
omlx_usage_window_timed_requests{model="q \"x\"/y",window="90d"} 6
omlx_usage_window_cache_efficiency{model="q \"x\"/y",window="today"} 0.3
omlx_usage_window_cache_efficiency{model="q \"x\"/y",window="90d"} 0.3
omlx_usage_window_generation_tps{model="q \"x\"/y",window="today"} 8.889
omlx_usage_window_generation_tps{model="q \"x\"/y",window="90d"} 8.889
omlx_usage_window_prefill_tps{model="q \"x\"/y",window="today"} 66.67
omlx_usage_window_prefill_tps{model="q \"x\"/y",window="90d"} 66.67
omlx_usage_window_tokens{model="m-null",kind="prompt",window="today"} 10
omlx_usage_window_tokens{model="q \"x\"/y",kind="prompt",window="today"} 100
omlx_usage_window_tokens{model="m-null",kind="prompt",window="90d"} 10
omlx_usage_window_tokens{model="q \"x\"/y",kind="prompt",window="90d"} 100
omlx_usage_window_tokens{model="m-null",kind="completion",window="today"} 2
omlx_usage_window_tokens{model="q \"x\"/y",kind="completion",window="today"} 20
omlx_usage_window_tokens{model="m-null",kind="completion",window="90d"} 2
omlx_usage_window_tokens{model="q \"x\"/y",kind="completion",window="90d"} 20
omlx_usage_window_tokens{model="m-null",kind="cached",window="today"} 0
omlx_usage_window_tokens{model="q \"x\"/y",kind="cached",window="today"} 30
omlx_usage_window_tokens{model="m-null",kind="cached",window="90d"} 0
omlx_usage_window_tokens{model="q \"x\"/y",kind="cached",window="90d"} 30
omlx_usage_window_seconds{model="q \"x\"/y",kind="prefill",window="today"} 1.5
omlx_usage_window_seconds{model="q \"x\"/y",kind="prefill",window="90d"} 1.5
omlx_usage_window_seconds{model="q \"x\"/y",kind="generation",window="today"} 2.25
omlx_usage_window_seconds{model="q \"x\"/y",kind="generation",window="90d"} 2.25
omlx_usage_window_seconds{model="q \"x\"/y",kind="request",window="today"} 4
omlx_usage_window_seconds{model="q \"x\"/y",kind="request",window="90d"} 4
# HELP omlx_requests_total Requests served. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_requests_total counter
# HELP omlx_tokens_total Tokens served per kind (prompt includes cached; cached is a subset; served = prompt+completion). Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_tokens_total counter
# HELP omlx_uptime_seconds Seconds since oMLX server start; resets on restart.
# TYPE omlx_uptime_seconds gauge
# HELP omlx_avg_prefill_tps Lifetime mean prefill throughput (tokens/s). GAUGE: lifetime mean; never use increase().
# TYPE omlx_avg_prefill_tps gauge
# HELP omlx_avg_generation_tps Lifetime mean generation throughput (tokens/s). GAUGE: lifetime mean; never use increase().
# TYPE omlx_avg_generation_tps gauge
# HELP omlx_cache_efficiency Lifetime cache efficiency in percent (100*cached/prompt). GAUGE.
# TYPE omlx_cache_efficiency gauge
# HELP omlx_api_key_set 1 when oMLX has an API key configured.
# TYPE omlx_api_key_set gauge
# HELP omlx_server_info Server identity and engine versions as labels; value is always 1.
# TYPE omlx_server_info gauge
# HELP omlx_kv_cache_hits_total KV-cache lookup hits per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_hits_total counter
# HELP omlx_kv_cache_misses_total KV-cache lookup misses per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_misses_total counter
# HELP omlx_kv_cache_evictions_total KV-cache evictions per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_evictions_total counter
# HELP omlx_kv_cache_saves_total KV-cache saves per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_saves_total counter
# HELP omlx_kv_cache_loads_total KV-cache loads per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_loads_total counter
# HELP omlx_kv_cache_errors_total KV-cache errors per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_kv_cache_errors_total counter
# HELP omlx_prefix_cache_hits_total Cumulative prefix-cache lookup hits per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_prefix_cache_hits_total counter
# HELP omlx_prefix_cache_misses_total Cumulative prefix-cache lookup misses per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_prefix_cache_misses_total counter
# HELP omlx_prefix_tokens_saved_total Prompt tokens not re-prefilled thanks to the prefix cache, per model. Cumulative since oMLX server start; resets on oMLX restart (increase() handles the reset).
# TYPE omlx_prefix_tokens_saved_total counter
# HELP omlx_kv_cache_indexed_blocks KV-cache blocks currently indexed per model. GAUGE.
# TYPE omlx_kv_cache_indexed_blocks gauge
# HELP omlx_kv_cache_disk_bytes KV-cache on-disk cache bytes per model. GAUGE.
# TYPE omlx_kv_cache_disk_bytes gauge
# HELP omlx_kv_cache_hot_bytes KV-cache hot (RAM) tier size in bytes per model. GAUGE.
# TYPE omlx_kv_cache_hot_bytes gauge
# HELP omlx_kv_cache_hot_entries KV-cache hot (RAM) tier entries per model. GAUGE.
# TYPE omlx_kv_cache_hot_entries gauge
omlx_requests_total 4321
omlx_tokens_total{kind="prompt"} 1000000
omlx_tokens_total{kind="completion"} 25000
omlx_tokens_total{kind="cached"} 900000
omlx_uptime_seconds 3600.5
omlx_avg_prefill_tps 600.5
omlx_avg_generation_tps 40.25
omlx_cache_efficiency 90.5
omlx_api_key_set 1
omlx_server_info{host="127.0.0.1",port="18000",engine_mlx_version="0.31.0",engine_mlx_lm_version="0.26.1"} 1
omlx_kv_cache_hits_total{model="llama-a"} 2860
omlx_kv_cache_hits_total{model="q \"x\"/y"} 10
omlx_kv_cache_misses_total{model="llama-a"} 4
omlx_kv_cache_evictions_total{model="llama-a"} 100
omlx_kv_cache_saves_total{model="llama-a"} 219
omlx_kv_cache_loads_total{model="llama-a"} 2860
omlx_kv_cache_errors_total{model="llama-a"} 0
omlx_prefix_cache_hits_total{model="llama-a"} 196
omlx_prefix_cache_misses_total{model="llama-a"} 2
omlx_prefix_tokens_saved_total{model="llama-a"} 22574352
omlx_kv_cache_indexed_blocks{model="llama-a"} 102
omlx_kv_cache_disk_bytes{model="llama-a",kind="used"} 138750463464
omlx_kv_cache_disk_bytes{model="llama-a",kind="max"} 214748364800
omlx_kv_cache_hot_bytes{model="llama-a"} 8385913728
omlx_kv_cache_hot_entries{model="llama-a"} 1
# HELP omlx_active_requests Requests currently in flight across all models. GAUGE: instantaneous queue state.
# TYPE omlx_active_requests gauge
# HELP omlx_waiting_requests Requests currently queued across all models. GAUGE: instantaneous queue state.
# TYPE omlx_waiting_requests gauge
# HELP omlx_model_memory_pool_bytes oMLX model-memory pool in bytes (used|max). GAUGE.
# TYPE omlx_model_memory_pool_bytes gauge
# HELP omlx_memory_pressure_bytes Memory-pressure governor: usage and thresholds in bytes (current|soft|hard). GAUGE.
# TYPE omlx_memory_pressure_bytes gauge
# HELP omlx_memory_pressure_enabled 1 when the memory-pressure governor is enabled.
# TYPE omlx_memory_pressure_enabled gauge
# HELP omlx_memory_pressure Memory-pressure level info metric: the active level has value 1.
# TYPE omlx_memory_pressure gauge
# HELP omlx_model_loaded 1 for each model currently loaded in oMLX (presence gauges: absent model = no series).
# TYPE omlx_model_loaded gauge
# HELP omlx_model_pinned 1 when the model is pinned in memory.
# TYPE omlx_model_pinned gauge
# HELP omlx_model_loading 1 while the model is loading.
# TYPE omlx_model_loading gauge
# HELP omlx_model_memory_bytes Model memory footprint in bytes per model (actual|estimated). GAUGE.
# TYPE omlx_model_memory_bytes gauge
# HELP omlx_model_requests Requests per model (active|waiting). GAUGE: instantaneous queue state.
# TYPE omlx_model_requests gauge
# HELP omlx_model_idle_seconds Seconds the loaded model has been idle. GAUGE.
# TYPE omlx_model_idle_seconds gauge
# HELP omlx_model_ttl_remaining_seconds Seconds until the loaded model is unloaded (null = no TTL). GAUGE.
# TYPE omlx_model_ttl_remaining_seconds gauge
omlx_active_requests 2
omlx_waiting_requests 1
omlx_model_memory_pool_bytes{kind="used"} 43000
omlx_model_memory_pool_bytes{kind="max"} 1000000
omlx_memory_pressure_bytes{level="current"} 43000
omlx_memory_pressure_bytes{level="soft"} 800000
omlx_memory_pressure_bytes{level="hard"} 900000
omlx_memory_pressure_enabled 1
omlx_memory_pressure{level="ok"} 1
omlx_model_loaded{model="llama-a"} 1
omlx_model_loaded{model="m-null"} 1
omlx_model_pinned{model="llama-a"} 1
omlx_model_pinned{model="m-null"} 0
omlx_model_loading{model="llama-a"} 1
omlx_model_loading{model="m-null"} 0
omlx_model_memory_bytes{model="llama-a",kind="actual"} 100000
omlx_model_memory_bytes{model="m-null",kind="actual"} 3000
omlx_model_memory_bytes{model="llama-a",kind="estimated"} 200000
omlx_model_memory_bytes{model="m-null",kind="estimated"} 4000
omlx_model_requests{model="llama-a",kind="active"} 2
omlx_model_requests{model="m-null",kind="active"} 0
omlx_model_requests{model="llama-a",kind="waiting"} 1
omlx_model_requests{model="m-null",kind="waiting"} 0
omlx_model_idle_seconds{model="llama-a"} 1.5
omlx_model_ttl_remaining_seconds{model="m-null"} 60.5
`

func TestEscapeLabelValue(t *testing.T) {
	tests := []struct{ in, want string }{
		{`plain`, `plain`},
		{`a"b`, `a\"b`},
		{`a\b`, `a\\b`},
		{"a\nb", `a\nb`},
		{"a\tb", `a\tb`},
		{"a\rb", "ab"}, // CR has no legal 0.0.4 escape: dropped
		{`q "x"/y`, `q \"x\"/y`},
	}
	for _, tc := range tests {
		if got := escapeLabelValue(tc.in); got != tc.want {
			t.Errorf("escapeLabelValue(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFmtFloat(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{16.386, "16.386"},
		{60, "60"},
		{math.Inf(1), "+Inf"},
		{math.Inf(-1), "-Inf"},
		{math.NaN(), "NaN"},
	}
	for _, tc := range tests {
		if got := fmtFloat(tc.in); got != tc.want {
			t.Errorf("fmtFloat(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidateLoopback(t *testing.T) {
	ok := []string{
		"http://127.0.0.1:8000", "http://127.0.0.2:8000", "http://localhost:8000",
		"http://[::1]:8000", "http://127.0.0.1:8000/",
	}
	for _, raw := range ok {
		got, err := validateLoopback(raw)
		if err != nil {
			t.Errorf("validateLoopback(%q) = %v, want ok", raw, err)
		}
		if strings.HasSuffix(got, "/") {
			t.Errorf("validateLoopback(%q) kept trailing slash: %q", raw, got)
		}
	}
	bad := []string{
		"http://example.com:8000", "http://10.0.0.1:8000", "ftp://127.0.0.1",
		"http://user:pass@127.0.0.1:8000", "127.0.0.1:8000",
	}
	for _, raw := range bad {
		if _, err := validateLoopback(raw); err == nil {
			t.Errorf("validateLoopback(%q) = nil, want error", raw)
		}
	}
}

func TestValidateWindow(t *testing.T) {
	for _, w := range []string{"today", "5m", "24h", "7d", "90d", "1w"} {
		if err := validateWindow(w); err != nil {
			t.Errorf("validateWindow(%q) = %v, want ok", w, err)
		}
	}
	for _, w := range []string{"", "d", "90x", "todayx", "9 0d", "-1d", "90dd"} {
		if err := validateWindow(w); err == nil {
			t.Errorf("validateWindow(%q) = nil, want error", w)
		}
	}
}

func TestResolveAdminKey(t *testing.T) {
	dir := t.TempDir()
	// Isolate from the developer's real Keychain: point securityBinary at a
	// non-existent path (keychain source disabled for this test).
	origSecurity := securityBinary
	t.Cleanup(func() { securityBinary = origSecurity })
	securityBinary = filepath.Join(dir, "no-security")

	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte(" filekey \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OMLX_ADMIN_KEY", "  envkey  ")
	t.Setenv("OMLX_ADMIN_KEY_FILE", keyFile)
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "envkey" {
		t.Errorf("env key: got %q, %v; want envkey (trimmed), env wins when non-empty", k, err)
	}

	t.Setenv("OMLX_ADMIN_KEY", "")
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "filekey" {
		t.Errorf("file key: got %q, %v; want filekey (trimmed)", k, err)
	}

	t.Setenv("OMLX_ADMIN_KEY_FILE", empty)
	if _, err := resolveAdminKey(defaultKeychainService); err == nil {
		t.Error("empty key file: want error")
	}

	t.Setenv("OMLX_ADMIN_KEY", "")
	t.Setenv("OMLX_ADMIN_KEY_FILE", "")
	if _, err := resolveAdminKey(defaultKeychainService); err == nil {
		t.Error("no key source: want error")
	}
}

func TestResolveAdminKeyKeychain(t *testing.T) {
	dir := t.TempDir()
	origSecurity := securityBinary
	t.Cleanup(func() { securityBinary = origSecurity })

	stub := filepath.Join(dir, "security")
	// Asserts the exact argv invariant: service + account flags, never the
	// key; anything else fails the lookup and the test.
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n[ \"$*\" = \"find-generic-password -s omlx-exporter -a tester -w\" ] || exit 1\necho ' keychainkey '\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubAnyAcct := filepath.Join(dir, "security-any-acct") // accepts any non-empty account
	if err := os.WriteFile(stubAnyAcct, []byte("#!/bin/sh\n[ \"$1\" = find-generic-password ] && [ \"$2\" = -s ] && [ \"$3\" = omlx-exporter ] && [ \"$4\" = -a ] && [ -n \"$5\" ] && [ \"$6\" = -w ] || exit 1\necho 'keychainkey'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubFail := filepath.Join(dir, "security-fail") // item missing / locked keychain
	if err := os.WriteFile(stubFail, []byte("#!/bin/sh\nexit 44\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte("filekey\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", "tester")
	t.Setenv("OMLX_ADMIN_KEY", "")

	securityBinary = stub
	t.Setenv("OMLX_ADMIN_KEY_FILE", "")
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "keychainkey" {
		t.Errorf("keychain key: got %q, %v; want keychainkey (trimmed)", k, err)
	}

	t.Setenv("OMLX_ADMIN_KEY", "envkey")
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "envkey" {
		t.Errorf("env must beat keychain: got %q, %v; want envkey", k, err)
	}
	t.Setenv("OMLX_ADMIN_KEY", "")

	securityBinary = stubFail
	t.Setenv("OMLX_ADMIN_KEY_FILE", keyFile)
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "filekey" {
		t.Errorf("failed lookup must fall through to file: got %q, %v; want filekey", k, err)
	}

	securityBinary = filepath.Join(dir, "no-security") // e.g. Linux: no CLI
	t.Setenv("OMLX_ADMIN_KEY_FILE", "")
	if _, err := resolveAdminKey(defaultKeychainService); err == nil {
		t.Error("no sources (no security CLI): want error")
	}

	// Empty USER (e.g. some service contexts) must fall back to the OS user
	// record: the stub succeeds only with a non-empty account argument.
	securityBinary = stubAnyAcct
	t.Setenv("USER", "")
	if k, err := resolveAdminKey(defaultKeychainService); err != nil || k != "keychainkey" {
		t.Errorf("empty USER: got %q, %v; want keychainkey via os/user fallback", k, err)
	}

	// Configurable service name: the stub only succeeds for the custom one.
	stubCustom := filepath.Join(dir, "security-custom")
	if err := os.WriteFile(stubCustom, []byte("#!/bin/sh\n[ \"$*\" = \"find-generic-password -s custom-svc -a tester -w\" ] || exit 1\necho customkey\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	securityBinary = stubCustom
	t.Setenv("USER", "tester")
	if k, err := resolveAdminKey("custom-svc"); err != nil || k != "customkey" {
		t.Errorf("custom service: got %q, %v; want customkey", k, err)
	}
}

func TestLoadFileConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "omlx-exporter", "config.json")

	if fc, err := loadFileConfig(); err != nil || fc != (fileConfig{}) {
		t.Errorf("missing file: got %+v, %v; want zero value, no error", fc, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"keychainService":"my-svc","omlx":"http://127.0.0.1:8123","listen":"127.0.0.1:9999","window":"7d","timeout":"3s"}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	fc, err := loadFileConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := fileConfig{KeychainService: "my-svc", OMLX: "http://127.0.0.1:8123", Listen: "127.0.0.1:9999", Window: "7d", Timeout: "3s"}
	if fc != want {
		t.Errorf("got %+v, want %+v", fc, want)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFileConfig(); err == nil {
		t.Error("malformed config: want error")
	}
}

func TestUsageModelsDualForm(t *testing.T) {
	var m usageModels
	if err := json.Unmarshal([]byte(`{"a":{"requests":1},"b":{"requests":2}}`), &m); err != nil {
		t.Fatalf("map form: %v", err)
	}
	if len(m.byID) != 2 || m.byID["b"].Requests != 2 {
		t.Errorf("map form: got %+v", m.byID)
	}
	if err := json.Unmarshal([]byte(`[{"model_id":"a","requests":5},{"model_id":"b","requests":6,"generation_tps":null}]`), &m); err != nil {
		t.Fatalf("array form: %v", err)
	}
	if len(m.byID) != 2 || m.byID["a"].Requests != 5 {
		t.Errorf("array form: got %+v", m.byID)
	}
	if err := json.Unmarshal([]byte(`[{"model_id":5}]`), &m); err == nil {
		t.Error("garbage models: want error")
	}
	// Discrimination edge cases (refactors of the two-pass decode must not
	// silently pass): empty forms decode to an empty map, null to nil.
	for _, body := range []string{`{}`, `[]`, `null`} {
		var mm usageModels
		if err := json.Unmarshal([]byte(body), &mm); err != nil {
			t.Errorf("%s: unexpected error %v", body, err)
		}
		if len(mm.byID) != 0 {
			t.Errorf("%s: got %+v, want empty", body, mm.byID)
		}
	}
	// A map literally keyed "model_id" is the map form, not an array entry.
	var mm usageModels
	if err := json.Unmarshal([]byte(`{"model_id":{"requests":3}}`), &mm); err != nil {
		t.Fatalf(`"model_id" key: %v`, err)
	}
	if mm.byID["model_id"].Requests != 3 {
		t.Errorf(`"model_id" key: got %+v`, mm.byID)
	}
	// Array entries with empty model_id are skipped (never emit model="").
	if err := json.Unmarshal([]byte(`[{"requests":1},{"model_id":"a","requests":2}]`), &mm); err != nil {
		t.Fatalf("empty model_id: %v", err)
	}
	if len(mm.byID) != 1 || mm.byID["a"].Requests != 2 {
		t.Errorf("empty model_id: got %+v, want only a=2", mm.byID)
	}
}

func TestRenderFamilyHelpSurvivesNullKind(t *testing.T) {
	// Only the completion kind is present, and its table entry carries no
	// help; the family header must still take the family's real help.
	got := render(config{window: "90d"}, []fetchResult{
		okResult(targetStatsAlltime, `{"total_completion_tokens":5}`),
	})
	if !strings.Contains(got, "# HELP omlx_tokens_total Tokens served per kind") {
		t.Errorf("family help lost when the help-carrying kind was null-omitted:\n%s", got)
	}
	if strings.Contains(got, "# HELP omlx_tokens_total \n") {
		t.Errorf("empty HELP line emitted")
	}
}

func TestRenderDuplicateModelIDsCollapse(t *testing.T) {
	// Duplicate upstream IDs must never emit duplicate series (strict
	// scrapers reject the whole exposition); last entry wins.
	got := render(config{window: "90d"}, []fetchResult{
		okResult(targetActivity, `{"models":[{"id":"m","pinned":false},{"id":"m","pinned":true}]}`),
	})
	if n := strings.Count(got, "omlx_model_loaded{model=\"m\"} 1"); n != 1 {
		t.Errorf("duplicate model_loaded series: %d\n%s", n, got)
	}
	if !strings.Contains(got, "omlx_model_pinned{model=\"m\"} 1") {
		t.Errorf("last-wins not honored:\n%s", got)
	}
}

func TestPick(t *testing.T) {
	if got := pick("", "b", "c"); got != "b" {
		t.Errorf("pick: got %q, want b", got)
	}
	if got := pick("", ""); got != "" {
		t.Errorf("pick all empty: got %q, want empty", got)
	}
}

func TestEndpoints(t *testing.T) {
	c := config{base: "http://127.0.0.1:8000", window: "90d"}
	got := c.endpoints()
	want := map[string]string{
		targetUsageWindow:  "http://127.0.0.1:8000/admin/api/usage?range=90d",
		targetUsageToday:   "http://127.0.0.1:8000/admin/api/usage?range=today",
		targetStatsAlltime: "http://127.0.0.1:8000/admin/api/stats?scope=alltime",
		targetActivity:     "http://127.0.0.1:8000/admin/api/activity",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("endpoints()[%q] = %q, want %q", k, got[k], w)
		}
	}
}

func TestPrettyJSON(t *testing.T) {
	if got := prettyJSON([]byte(`{"a":1}`)); got != "{\n  \"a\": 1\n}\n" {
		t.Errorf("prettyJSON = %q", got)
	}
	if got := prettyJSON([]byte(`not json`)); got != "not json\n" {
		t.Errorf("prettyJSON fallback = %q", got)
	}
}

// usageJSON is a raw upstream-shape literal (deliberately NOT built from
// Go types): one fully-populated model with a quote/slash ID and one model
// with null speed fields.
const usageJSON = `{"enabled":true,"range":"%s","totals":{},"models":{` +
	`"m-null":{"requests":1,"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"cached_tokens":0,` +
	`"prefill_seconds":null,"generation_seconds":null,"request_seconds":null,"timed_requests":0,` +
	`"cache_efficiency":null,"generation_tps":null,"prefill_tps":null,"average_request_seconds":null},` +
	`"q \"x\"/y":{"requests":7,"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"cached_tokens":30,` +
	`"prefill_seconds":1.5,"generation_seconds":2.25,"request_seconds":4,"timed_requests":6,` +
	`"cache_efficiency":0.3,"generation_tps":8.889,"prefill_tps":66.67,"average_request_seconds":0.5}}}`

// Pinned stats/activity fixtures for the golden (shapes from schemas.go;
// unknown-engine must not leak a label; nulls must omit series).
const statsJSON = `{"total_requests":4321,"total_prompt_tokens":1000000,"total_completion_tokens":25000,` +
	`"total_cached_tokens":900000,"cache_efficiency":90.5,"avg_prefill_tps":600.5,"avg_generation_tps":40.25,` +
	`"uptime_seconds":3600.5,"host":"127.0.0.1","port":18000,"api_key_set":true,` +
	`"engines":{"mlx":{"name":"mlx","version":"0.31.0"},"mlx-lm":{"name":"mlx-lm","version":"0.26.1"},"unknown-engine":{"version":"9"}},` +
	`"active_models":{"models":[]},` +
	`"runtime_cache":{"models":[` +
	`{"id":"llama-a","hits":2860,"misses":4,"evictions":100,"saves":219,"loads":2860,"errors":0,` +
	`"indexed_blocks":102,"total_size_bytes":138750463464,"max_size_bytes":214748364800,` +
	`"hot_cache_size_bytes":8385913728,"hot_cache_entries":1,` +
	`"cache_rates":{"windows":{"5m":{"prefix_hit_rate":1.0}},"cumulative":{"prefix_hits":196,"prefix_misses":2,"prefix_tokens_saved":22574352}}},` +
	`{"id":"q \"x\"/y","hits":10}]}}`

const activityJSON = `{"models":[` +
	`{"id":"llama-a","estimated_size":200000,"actual_size":100000,"pinned":true,"is_loading":true,` +
	`"active_requests":2,"waiting_requests":1,"idle_seconds":1.5,"ttl_remaining_seconds":null},` +
	`{"id":"m-null","estimated_size":4000,"actual_size":3000,"pinned":false,"is_loading":false,` +
	`"active_requests":0,"waiting_requests":0,"idle_seconds":null,"ttl_remaining_seconds":60.5}],` +
	`"model_memory_used":43000,"model_memory_max":1000000,` +
	`"memory_pressure":{"enabled":true,"current_bytes":43000,"soft_bytes":800000,"hard_bytes":900000,"pressure_level":"ok"},` +
	`"total_active_requests":2,"total_waiting_requests":1}`

func okResult(target, body string) fetchResult {
	return fetchResult{target: target, body: []byte(body), status: 200, ok: true}
}

func TestRenderGolden(t *testing.T) {
	c := config{window: "90d"}
	results := []fetchResult{
		okResult(targetUsageWindow, fmt.Sprintf(usageJSON, "90d")),
		okResult(targetUsageToday, fmt.Sprintf(usageJSON, "today")),
		okResult(targetStatsAlltime, statsJSON),
		okResult(targetActivity, activityJSON),
	}
	got := render(c, results)
	if !strings.HasPrefix(got, "# HELP omlx_collector_build_info") {
		t.Errorf("body does not start with first HELP line")
	}
	if p := os.Getenv("UPDATE_GOLDEN"); p != "" { // regen helper: UPDATE_GOLDEN=gold.txt go test -run TestRenderGolden
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got != golden {
		t.Errorf("render mismatch\ngot:\n%s\nwant:\n%s", got, golden)
	}
}

func TestRenderDegradedTargets(t *testing.T) {
	c := config{window: "90d"}
	results := []fetchResult{
		{target: targetUsageWindow, status: 502, err: context.DeadlineExceeded},
		okResult(targetUsageToday, `[]`), // 200, valid JSON, wrong shape: parse failure
		okResult(targetStatsAlltime, `{"a":1}`),
		okResult(targetActivity, `{"a":1}`),
	}
	got := render(c, results)
	for _, want := range []string{
		"omlx_target_up{target=\"usage-window\"} 0\n",
		"omlx_target_up{target=\"usage-today\"} 1\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("body missing %q", want)
		}
	}
	for _, bad := range []string{"omlx_usage_history_enabled", "omlx_usage_window_requests{", "omlx_usage_window_tokens{"} {
		if strings.Contains(got, bad) {
			t.Errorf("body must not contain %q (no parseable usage data)", bad)
		}
	}
}

func TestScrapeAllUp(t *testing.T) {
	var mu sync.Mutex
	var auths []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprintf(w, `{"enabled":true,"range":"x","totals":{},"models":{}}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := config{base: srv.URL, window: "90d", timeout: 5 * time.Second}
	results := scrape(context.Background(), c, "testkey")
	if len(results) != 4 {
		t.Fatalf("scrape returned %d results, want 4", len(results))
	}
	for _, res := range results {
		if !res.ok {
			t.Errorf("target %s: ok=false, err=%v", res.target, res.err)
		}
	}
	if len(auths) != 4 {
		t.Fatalf("server saw %d requests, want 4", len(auths))
	}
	for _, a := range auths {
		if a != "Bearer testkey" {
			t.Errorf("Authorization = %q, want %q", a, "Bearer testkey")
		}
	}
}

func TestScrapeAllDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := config{base: srv.URL, window: "90d", timeout: 5 * time.Second}
	for _, res := range scrape(context.Background(), c, "k") {
		if res.ok || res.status != 500 {
			t.Errorf("target %s: ok=%v status=%d, want ok=false status=500", res.target, res.ok, res.status)
		}
	}
}

func TestScrapeRejectsOffLoopbackRedirect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/api/usage", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/steal", http.StatusFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := config{base: srv.URL, window: "90d", timeout: 5 * time.Second}
	for _, res := range scrape(context.Background(), c, "k") {
		if res.target == targetUsageWindow || res.target == targetUsageToday {
			if res.ok || res.status != http.StatusFound {
				t.Errorf("target %s: ok=%v status=%d; off-loopback redirect must not be followed",
					res.target, res.ok, res.status)
			}
		}
	}
}

func TestServeMethodAndPaths(t *testing.T) {
	c := config{base: "http://127.0.0.1:1", window: "90d", timeout: time.Second}
	srv := httptest.NewServer(serve(c, "k"))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/metrics", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /metrics: got %d, want 405", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /nope: got %d, want 404", resp.StatusCode)
	}
}

func TestFetchBodyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", maxBodyBytes+1)))
	}))
	defer srv.Close()
	res := fetch(context.Background(), (&config{timeout: 10 * time.Second}).httpClient(), "k", "big", srv.URL)
	if res.ok {
		t.Fatal("oversized body must not be ok")
	}
	if res.err == nil || !strings.Contains(res.err.Error(), "exceeds 16 MiB") {
		t.Errorf("err = %v, want \"exceeds 16 MiB\"", res.err)
	}
}
