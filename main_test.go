package main

import (
	"context"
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

func okResult(target, body string) fetchResult {
	return fetchResult{target: target, body: []byte(body), status: 200, ok: true}
}

func TestRenderGolden(t *testing.T) {
	c := config{window: "90d"}
	results := []fetchResult{
		okResult(targetUsageWindow, fmt.Sprintf(usageJSON, "90d")),
		okResult(targetUsageToday, fmt.Sprintf(usageJSON, "today")),
		okResult(targetStatsAlltime, `{"a":1}`),
		okResult(targetActivity, `{"a":1}`),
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
