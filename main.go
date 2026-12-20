// Command omlx-exporter is a small Prometheus exporter for oMLX, a local LLM
// server. It polls oMLX's admin API over loopback using the MAIN API key and
// exposes only GET /metrics.
//
// Security posture:
//   - All polling targets must be loopback (the main key is sent as a bearer
//     token; it must never leave the machine).
//   - The main API key comes from the environment (OMLX_ADMIN_KEY), the
//     macOS Keychain (generic password, service "omlx-exporter"), or a file
//     (OMLX_ADMIN_KEY_FILE); it is never taken from process args and never
//     logged.
//   - Access control for /metrics is the network itself: it listens on the
//     private LAN/VPN by default; there is no auth on /metrics.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// build is stamped at build time via
// -ldflags "-X main.build=$(git rev-parse --short HEAD)".
var build = "dev"

const (
	// windowToday is the window label value for the range=today response.
	windowToday = "today"

	targetUsageWindow  = "usage-window"
	targetUsageToday   = "usage-today"
	targetStatsAlltime = "stats-alltime"
	targetActivity     = "activity"
)

// loopbackHosts are the only hostnames the exporter will poll with the main
// key attached.
var loopbackHosts = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}

// ---------------------------------------------------------------------------
// Upstream schemas
// ---------------------------------------------------------------------------

// usageResponse models GET /admin/api/usage?range=<window>, documented in
// oMLX's docs/usage-analytics.md. Null speed fields mean "omit the series",
// not zero; numeric fields absent from JSON decode as 0.
type usageResponse struct {
	Enabled *bool                     `json:"enabled"`
	Range   string                    `json:"range"`
	Totals  usageAggregate            `json:"totals"`
	Models  map[string]usageAggregate `json:"models"`
}

// usageAggregate is one canonical-model-ID -> aggregate entry. Pointer fields
// are the nullable speed fields documented upstream.
type usageAggregate struct {
	Requests              int64    `json:"requests"`
	PromptTokens          int64    `json:"prompt_tokens"`
	CompletionTokens      int64    `json:"completion_tokens"`
	TotalTokens           int64    `json:"total_tokens"`
	CachedTokens          int64    `json:"cached_tokens"`
	PrefillSeconds        *float64 `json:"prefill_seconds"`
	GenerationSeconds     *float64 `json:"generation_seconds"`
	RequestSeconds        *float64 `json:"request_seconds"`
	TimedRequests         int64    `json:"timed_requests"`
	CacheEfficiency       *float64 `json:"cache_efficiency"`
	GenerationTPS         *float64 `json:"generation_tps"`
	PrefillTPS            *float64 `json:"prefill_tps"`
	AverageRequestSeconds *float64 `json:"average_request_seconds"`
}

// ---------------------------------------------------------------------------
// TODO(pinned-cumulative-mapping): stats?scope=alltime -> monotonic counters
// ---------------------------------------------------------------------------
// GET /admin/api/stats?scope=alltime and /admin/api/activity are undocumented
// upstream: this build fetches them for omlx_target_up only and never guesses
// fields. To pin the schema, capture `omlx-exporter -dump stats` (same for
// activity/server-info/device-info) on the deployed build, then implement here:
//   1. Decode the capture into struct types.
//   2. Map cumulative fields (lifetime requests/tokens, uptime, queue depth)
//      to new *_total TYPE-counter metrics, plus any steady-state gauges.
//   3. Counters must never decrease across scrapes; values that can shrink
//      (rolling windows) belong in gauges.
//   4. Teach test/mock/main.go the pinned shape; assert the new series in
//      test/smoke.sh.
// Keep this TODO id so `rg pinned-cumulative-mapping` finds it.
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Config
// ---------------------------------------------------------------------------

type config struct {
	listen  string
	base    string // validated loopback base URL of oMLX, no trailing slash
	window  string // validated usage range (e.g. "90d"); becomes the window label
	timeout time.Duration
}

// Keychain integration (macOS): the exporter auto-detects a generic password
// with a service name for the current user, so installs need no env vars and
// no key file. The default name is defaultKeychainService; --keychain-service
// or the config file's keychainService overrides it. securityBinary is a var
// for tests. Where the security CLI is absent (e.g. Linux CI) the lookup is a
// no-op; where an unrelated binary occupies the path it fails safe to "".
const defaultKeychainService = "omlx-exporter"

var securityBinary = "/usr/bin/security"

// keychainKey returns the trimmed key from the macOS Keychain for the given
// service name, or "" when unavailable (no security CLI, item missing,
// keychain locked, timeout). Failure is non-fatal: resolution falls through
// to the file source.
func keychainKey(service string) string {
	if service == "" {
		return ""
	}
	if _, err := os.Stat(securityBinary); err != nil {
		return ""
	}
	acct := os.Getenv("USER")
	if acct == "" {
		if u, err := user.Current(); err == nil {
			acct = u.Username
		}
	}
	if acct == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The secret travels only on the stdout pipe: argv carries the service
	// name and account, never the key (asserted in TestResolveAdminKeyKeychain).
	out, err := exec.CommandContext(ctx, securityBinary,
		"find-generic-password", "-s", service, "-a", acct, "-w").Output()
	if err != nil {
		return "" // item missing, locked keychain, timeout; ExitError.Stderr discarded
	}
	return strings.TrimSpace(string(out))
}

// resolveAdminKey reads the main API key from OMLX_ADMIN_KEY, then the
// macOS Keychain (service as configured, current user), then the file named
// by OMLX_ADMIN_KEY_FILE. Whitespace is trimmed. The key value is never
// logged, only the source.
func resolveAdminKey(service string) (string, error) {
	if v := strings.TrimSpace(os.Getenv("OMLX_ADMIN_KEY")); v != "" {
		return v, nil
	}
	if k := keychainKey(service); k != "" {
		return k, nil
	}
	if f := strings.TrimSpace(os.Getenv("OMLX_ADMIN_KEY_FILE")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read OMLX_ADMIN_KEY_FILE %q: %w", f, err)
		}
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, nil
		}
		return "", fmt.Errorf("OMLX_ADMIN_KEY_FILE %q is empty", f)
	}
	return "", fmt.Errorf("no admin key: store it in the macOS Keychain (security add-generic-password -U -a \"$USER\" -s %s -w), set OMLX_ADMIN_KEY (env), or OMLX_ADMIN_KEY_FILE (path to a chmod-600 file); the key is never accepted as a process arg", service)
}

// fileConfig is the non-secret settings file at
// ~/.config/omlx-exporter/config.json (XDG_CONFIG_HOME is respected).
// Secrets must never live in it: it references keychain/file sources, it
// does not contain keys.
type fileConfig struct {
	KeychainService string `json:"keychainService"`
	OMLX            string `json:"omlx"`
	Listen          string `json:"listen"`
	Window          string `json:"window"`
	Timeout         string `json:"timeout"` // Go duration, e.g. "10s"
}

// configPath is the settings file location; "" when undeterminable.
func configPath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "omlx-exporter", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "omlx-exporter", "config.json")
}

// loadFileConfig reads the settings file. A missing file is not an error.
func loadFileConfig() (fileConfig, error) {
	var fc fileConfig
	p := configPath()
	if p == "" {
		return fc, nil
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return fc, nil
	}
	if err != nil {
		return fc, fmt.Errorf("read config %s: %w", p, err)
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return fc, fmt.Errorf("parse config %s: %w", p, err)
	}
	return fc, nil
}

// pick returns the first non-empty value.
func pick(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// validateLoopback enforces that the polling target is loopback. It is also
// used as the redirect policy: every hop must pass it.
func validateLoopback(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse --omlx: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("--omlx must be an http(s) URL, got %q", raw)
	}
	if u.User != nil {
		// Userinfo would be echoed into fetch-error logs and is useless
		// against oMLX's bearer-auth API.
		return "", fmt.Errorf("--omlx URL must not contain userinfo")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return "", fmt.Errorf("--omlx target %q is not loopback: the main API key must only be sent over loopback", host)
		}
	} else if !loopbackHosts[host] {
		// Only the loopback names are accepted; arbitrary names resolving
		// (e.g. via /etc/hosts) to a loopback IP are not.
		return "", fmt.Errorf("--omlx target host %q is not a loopback name (127.0.0.1, localhost, ::1) or loopback IP", host)
	}
	return strings.TrimRight(raw, "/"), nil
}

// validateWindow keeps the range= query parameter to the documented grammar
// ("today" or digits + one of m/h/d/w), so the flag can never inject URL
// content.
func validateWindow(w string) error {
	const grammar = `--window must be "today" or <digits><unit m/h/d/w>, e.g. 90d`
	if w == "today" {
		return nil
	}
	if len(w) < 2 || strings.IndexByte("mhdw", w[len(w)-1]) < 0 {
		return fmt.Errorf("%s (got %q)", grammar, w)
	}
	for _, r := range w[:len(w)-1] {
		if r < '0' || r > '9' {
			return fmt.Errorf("%s (got %q)", grammar, w)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scraping
// ---------------------------------------------------------------------------

type fetchResult struct {
	target string
	url    string
	body   []byte
	status int
	ok     bool // HTTP 200 + parseable JSON
	err    error
}

func (c config) endpoints() map[string]string {
	q := url.Values{"range": []string{c.window}}
	return map[string]string{
		targetUsageWindow:  c.base + "/admin/api/usage?" + q.Encode(),
		targetUsageToday:   c.base + "/admin/api/usage?range=today",
		targetStatsAlltime: c.base + "/admin/api/stats?scope=alltime",
		targetActivity:     c.base + "/admin/api/activity",
	}
}

// maxBodyBytes caps an upstream response body.
const maxBodyBytes = 16 << 20

// httpClient builds the per-scrape client. Redirects are part of the loopback
// guarantee: a hop that fails validateLoopback is not followed, and the 3xx
// surfaces as an unavailable target.
func (c config) httpClient() *http.Client {
	return &http.Client{
		Timeout: c.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if _, err := validateLoopback(req.URL.String()); err != nil {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// fetch performs one admin API GET with the bearer key. Errors are for
// stderr logging; the key itself is never part of an error message.
func fetch(ctx context.Context, client *http.Client, key, label, endpoint string) fetchResult {
	res := fetchResult{target: label, url: endpoint}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		res.err = err
		return res
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		res.err = err
		return res
	}
	defer resp.Body.Close()
	res.status = resp.StatusCode
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		res.err = err
		return res
	}
	if len(body) > maxBodyBytes {
		res.err = fmt.Errorf("response from %s exceeds %d MiB", label, maxBodyBytes>>20)
		return res
	}
	res.body = body
	if resp.StatusCode != http.StatusOK {
		res.err = fmt.Errorf("HTTP %d from %s", resp.StatusCode, label)
		return res
	}
	if !json.Valid(body) {
		res.err = fmt.Errorf("response from %s is not valid JSON", label)
		return res
	}
	res.ok = true
	return res
}

// scrape fans out all four endpoints concurrently under one timeout and
// returns them in fixed order.
func scrape(ctx context.Context, c config, key string) []fetchResult {
	order := []string{targetUsageWindow, targetUsageToday, targetStatsAlltime, targetActivity}
	endpoints := c.endpoints()
	results := make([]fetchResult, len(order))
	client := c.httpClient()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, label := range order {
		wg.Add(1)
		go func(i int, label string) {
			defer wg.Done()
			results[i] = fetch(ctx, client, key, label, endpoints[label])
		}(i, label)
	}
	wg.Wait()
	return results
}

// ---------------------------------------------------------------------------
// Metrics rendering (text format 0.0.4)
// ---------------------------------------------------------------------------

// escapeLabelValue escapes label values per text format 0.0.4, which defines
// exactly \\, \", \n, \t; CR has no legal escape and is dropped (emitting \r
// would poison the whole scrape for strict parsers).
func escapeLabelValue(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			// No legal 0.0.4 escape for CR: drop it.
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// fmtFloat renders a sample value legal in text format 0.0.4;
// strconv.FormatFloat already emits +Inf/-Inf/NaN for the special values.
func fmtFloat(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func writeHeader(b *bytes.Buffer, name, typ, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func writeSample(b *bytes.Buffer, name, labels string, value string) {
	if labels == "" {
		fmt.Fprintf(b, "%s %s\n", name, value)
		return
	}
	fmt.Fprintf(b, "%s{%s} %s\n", name, labels, value)
}

// usageBundle pairs a window label with a parsed usage response.
type usageBundle struct {
	window string
	data   *usageResponse
}

// windowMetric maps one upstream usage-aggregate field to one metric family.
// pick returns ok=false for null/absent upstream fields: their series are
// omitted, never zeroed. Entries of the same family (tokens, seconds) are
// adjacent and share name/help.
type windowMetric struct {
	name string
	help string
	kind string // value of the optional "kind" label ("" = no kind label)
	pick func(usageAggregate) (string, bool)
}

func intGauge(get func(usageAggregate) int64) func(usageAggregate) (string, bool) {
	return func(a usageAggregate) (string, bool) { return strconv.FormatInt(get(a), 10), true }
}

func nullFloatGauge(get func(usageAggregate) *float64) func(usageAggregate) (string, bool) {
	return func(a usageAggregate) (string, bool) {
		if v := get(a); v != nil {
			return fmtFloat(*v), true
		}
		return "", false
	}
}

const gaugeRolling = "GAUGE: rolling-window sums shrink; never use increase()."

var windowMetrics = []windowMetric{
	{name: "omlx_usage_window_requests", help: "Requests in the window per model. " + gaugeRolling,
		pick: intGauge(func(a usageAggregate) int64 { return a.Requests })},
	{name: "omlx_usage_window_timed_requests", help: "Requests with timing data in the window per model. " + gaugeRolling,
		pick: intGauge(func(a usageAggregate) int64 { return a.TimedRequests })},
	{name: "omlx_usage_window_cache_efficiency", help: "cached_tokens/prompt_tokens in the window per model. GAUGE: rolling-window ratio; never use increase().",
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.CacheEfficiency })},
	{name: "omlx_usage_window_generation_tps", help: "sum(completion tokens)/sum(generation seconds) in the window per model. GAUGE: window mean; never use increase().",
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.GenerationTPS })},
	{name: "omlx_usage_window_prefill_tps", help: "sum(prompt tokens)/sum(prefill seconds) in the window per model. GAUGE: window mean; never use increase().",
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.PrefillTPS })},
	{name: "omlx_usage_window_tokens", kind: "prompt", help: "Tokens in the window per model and kind (prompt includes cached; cached is a subset). " + gaugeRolling,
		pick: intGauge(func(a usageAggregate) int64 { return a.PromptTokens })},
	{name: "omlx_usage_window_tokens", kind: "completion", help: "",
		pick: intGauge(func(a usageAggregate) int64 { return a.CompletionTokens })},
	{name: "omlx_usage_window_tokens", kind: "cached", help: "",
		pick: intGauge(func(a usageAggregate) int64 { return a.CachedTokens })},
	{name: "omlx_usage_window_seconds", kind: "prefill", help: "Seconds in the window per model and kind (prefill|generation|request). " + gaugeRolling,
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.PrefillSeconds })},
	{name: "omlx_usage_window_seconds", kind: "generation", help: "",
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.GenerationSeconds })},
	{name: "omlx_usage_window_seconds", kind: "request", help: "",
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.RequestSeconds })},
}

// windowLabels renders model[,kind],window label sets with escaping.
func windowLabels(model, kind, window string) string {
	l := `model="` + escapeLabelValue(model) + `"`
	if kind != "" {
		l += `,kind="` + kind + `"`
	}
	return l + `,window="` + escapeLabelValue(window) + `"`
}

// render builds the full /metrics body from one scrape.
func render(c config, results []fetchResult) string {
	byTarget := make(map[string]fetchResult, len(results))
	for _, r := range results {
		byTarget[r.target] = r
	}

	b := &bytes.Buffer{}
	writeHeader(b, "omlx_collector_build_info", "gauge", "Build identifier of this omlx-exporter instance.")
	writeSample(b, "omlx_collector_build_info", `build="`+escapeLabelValue(build)+`"`, "1")

	writeHeader(b, "omlx_target_up", "gauge", "1 when the oMLX admin API target returned HTTP 200 with parseable JSON.")
	for _, target := range []string{targetUsageWindow, targetUsageToday, targetStatsAlltime, targetActivity} {
		v := "0"
		if byTarget[target].ok {
			v = "1"
		}
		writeSample(b, "omlx_target_up", `target="`+target+`"`, v)
	}

	// Parse the (documented) usage responses; today first, then the window.
	var bundles []usageBundle
	for _, pair := range []struct {
		target string
		window string
	}{
		{targetUsageToday, windowToday},
		{targetUsageWindow, c.window},
	} {
		r := byTarget[pair.target]
		if !r.ok {
			continue
		}
		var u usageResponse
		if err := json.Unmarshal(r.body, &u); err != nil {
			log.Printf("parse %s: %v", r.target, err)
			continue
		}
		bundles = append(bundles, usageBundle{window: pair.window, data: &u})
	}

	// Usage history enabled flag: the first available usage response wins
	// (today first); omitted when the field is absent upstream.
	for _, bu := range bundles {
		if bu.data.Enabled != nil {
			writeHeader(b, "omlx_usage_history_enabled", "gauge", "oMLX usage history enabled flag (from the usage response).")
			v := "0"
			if *bu.data.Enabled {
				v = "1"
			}
			writeSample(b, "omlx_usage_history_enabled", "", v)
			break
		}
	}

	// Window gauges: all HELP/TYPE headers first, then one family at a
	// time; within a family, windows in fixed order (today, then the
	// configured window), models sorted within each window.
	prevName := ""
	for _, m := range windowMetrics {
		if m.name != prevName {
			writeHeader(b, m.name, "gauge", m.help)
			prevName = m.name
		}
	}
	for _, m := range windowMetrics {
		for _, bu := range bundles {
			for _, model := range sortedModels(bu.data) {
				if v, ok := m.pick(bu.data.Models[model]); ok {
					writeSample(b, m.name, windowLabels(model, m.kind, bu.window), v)
				}
			}
		}
	}

	return b.String()
}

func sortedModels(u *usageResponse) []string {
	models := make([]string, 0, len(u.Models))
	for m := range u.Models {
		models = append(models, m)
	}
	sort.Strings(models)
	return models
}

// ---------------------------------------------------------------------------
// Server / main
// ---------------------------------------------------------------------------

func serve(c config, key string) http.Handler {
	mux := http.NewServeMux()
	var mu sync.Mutex
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock() // one scrape at a time keeps upstream load bounded
		results := scrape(r.Context(), c, key)
		mu.Unlock()
		for _, res := range results {
			if res.err != nil {
				log.Printf("fetch %s (%s): %v", res.target, res.url, res.err)
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		io.WriteString(w, render(c, results))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	return mux
}

// dumpEndpoints maps --dump values to admin API paths for schema pinning.
var dumpEndpoints = map[string]string{
	"usage":       "/admin/api/usage", // uses --window
	"today":       "/admin/api/usage?range=today",
	"stats":       "/admin/api/stats?scope=alltime",
	"activity":    "/admin/api/activity",
	"server-info": "/admin/api/server-info",
	"device-info": "/admin/api/device-info",
}

func prettyJSON(raw []byte) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		// Not valid JSON: print raw so nothing is lost.
		return string(raw) + "\n"
	}
	buf.WriteString("\n")
	return buf.String()
}

func main() {
	listen := flag.String("listen", "", "address to listen on for GET /metrics (private LAN/VPN is the access control); default 0.0.0.0:9101")
	omlx := flag.String("omlx", "", "oMLX base URL; MUST be loopback (the main key is sent to it); default http://127.0.0.1:8000")
	window := flag.String("window", "", "usage window to poll, passed to range= (e.g. 24h, 7d, 90d); becomes the window label; default 90d")
	timeout := flag.Duration("timeout", 0, "per-scrape upstream fetch timeout; default 10s")
	keychainService := flag.String("keychain-service", "", "macOS Keychain service name for the main API key; default omlx-exporter")
	dump := flag.String("dump", "", "print raw pretty JSON for usage|today|stats|activity|server-info|device-info and exit")
	flag.Parse()

	fc, err := loadFileConfig()
	if err != nil {
		log.Fatal(err)
	}
	// Cascade: flags > config file > defaults. Secrets live in none of
	// these: the key comes from env/Keychain/key-file only.
	timeoutVal := *timeout
	if timeoutVal == 0 && fc.Timeout != "" {
		d, err := time.ParseDuration(fc.Timeout)
		if err != nil {
			log.Fatalf("config timeout %q: %v", fc.Timeout, err)
		}
		timeoutVal = d
	}
	if timeoutVal == 0 {
		timeoutVal = 10 * time.Second
	}

	if *dump != "" {
		if _, ok := dumpEndpoints[*dump]; !ok {
			log.Fatalf("unsupported -dump %q (want usage|today|stats|activity|server-info|device-info)", *dump)
		}
	}
	key, err := resolveAdminKey(pick(*keychainService, fc.KeychainService, defaultKeychainService))
	if err != nil {
		log.Fatal(err)
	}
	base, err := validateLoopback(pick(*omlx, fc.OMLX, "http://127.0.0.1:8000"))
	if err != nil {
		log.Fatal(err)
	}
	c := config{listen: pick(*listen, fc.Listen, "0.0.0.0:9101"), base: base, window: pick(*window, fc.Window, "90d"), timeout: timeoutVal}

	if *dump != "" {
		if err := validateWindow(c.window); err != nil {
			log.Fatal(err)
		}
		endpoint := dumpEndpoints[*dump]
		if *dump == "usage" {
			endpoint += "?range=" + c.window
		}
		res := fetch(context.Background(), c.httpClient(), key, "dump-"+*dump, c.base+endpoint)
		if res.err != nil {
			log.Fatalf("dump %s: %v", *dump, res.err)
		}
		fmt.Print(prettyJSON(res.body))
		return
	}

	if err := validateWindow(c.window); err != nil {
		log.Fatal(err)
	}
	if c.window == windowToday {
		log.Fatal(`--window "today" is reserved: the range=today scrape already owns the window="today" label`)
	}

	// Fail fast on a malformed --listen; binding 0.0.0.0 is the documented
	// default (the private LAN/VPN is the access control).
	if _, _, err := net.SplitHostPort(c.listen); err != nil {
		log.Fatalf("invalid --listen %q: %v", c.listen, err)
	}

	server := &http.Server{
		Addr:              c.listen,
		Handler:           serve(c, key),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("omlx-exporter listening on %s (omlx=%s window=%s timeout=%s build=%s)", c.listen, c.base, c.window, c.timeout, build)
	log.Fatal(server.ListenAndServe())
}
