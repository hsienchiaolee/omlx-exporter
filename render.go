package main

// Metrics rendering (text format 0.0.4): pure function of one scrape's
// results; all rendering rules (null omission, label escaping, family order)
// are pinned by the golden test.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
)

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

// Window family help strings (see the rolling-gauge rule above).
const (
	helpWindowRequests = "Requests in the window per model. " + gaugeRolling
	helpWindowTimed    = "Requests with timing data in the window per model. " + gaugeRolling
	helpWindowCacheEff = "cached_tokens/prompt_tokens in the window per model. " +
		"GAUGE: rolling-window ratio; never use increase()."
	helpWindowGenTPS = "sum(completion tokens)/sum(generation seconds) in the window per model. " +
		"GAUGE: window mean; never use increase()."
	helpWindowPrefillTPS = "sum(prompt tokens)/sum(prefill seconds) in the window per model. " +
		"GAUGE: window mean; never use increase()."
	helpWindowTokens = "Tokens in the window per model and kind " +
		"(prompt includes cached; cached is a subset). " + gaugeRolling
	helpWindowSeconds = "Seconds in the window per model and kind (prefill|generation|request). " + gaugeRolling
)

var windowMetrics = []windowMetric{
	{name: "omlx_usage_window_requests", help: helpWindowRequests,
		pick: intGauge(func(a usageAggregate) int64 { return a.Requests })},
	{name: "omlx_usage_window_timed_requests", help: helpWindowTimed,
		pick: intGauge(func(a usageAggregate) int64 { return a.TimedRequests })},
	{name: "omlx_usage_window_cache_efficiency", help: helpWindowCacheEff,
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.CacheEfficiency })},
	{name: "omlx_usage_window_generation_tps", help: helpWindowGenTPS,
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.GenerationTPS })},
	{name: "omlx_usage_window_prefill_tps", help: helpWindowPrefillTPS,
		pick: nullFloatGauge(func(a usageAggregate) *float64 { return a.PrefillTPS })},
	{name: "omlx_usage_window_tokens", kind: "prompt", help: helpWindowTokens,
		pick: intGauge(func(a usageAggregate) int64 { return a.PromptTokens })},
	{name: "omlx_usage_window_tokens", kind: "completion", help: "",
		pick: intGauge(func(a usageAggregate) int64 { return a.CompletionTokens })},
	{name: "omlx_usage_window_tokens", kind: "cached", help: "",
		pick: intGauge(func(a usageAggregate) int64 { return a.CachedTokens })},
	{name: "omlx_usage_window_seconds", kind: "prefill", help: helpWindowSeconds,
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
	for _, target := range []string{targetUsageWindow, targetUsageToday, targetStatsAlltime,
		targetActivity, targetStatus} {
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
				if v, ok := m.pick(bu.data.Models.byID[model]); ok {
					writeSample(b, m.name, windowLabels(model, m.kind, bu.window), v)
				}
			}
		}
	}

	// Pinned stats/activity metrics (schema mapping documented in schemas.go).
	// The status target carries the oMLX version label for server_info; a
	// down/empty status target just omits that label.
	var omlxVersion string
	if r := byTarget[targetStatus]; r.ok {
		var st statusResponse
		if err := json.Unmarshal(r.body, &st); err != nil {
			log.Printf("parse %s: %v", r.target, err)
		} else {
			omlxVersion = st.Version
		}
	}
	var st *statsResponse
	if r := byTarget[targetStatsAlltime]; r.ok {
		var s statsResponse
		if err := json.Unmarshal(r.body, &s); err != nil {
			log.Printf("parse %s: %v", r.target, err)
		} else {
			st = &s
			renderStats(b, st, omlxVersion)
		}
	}
	// The activity families render from the activity target; when that target
	// is down, the identical active_models subtree embedded in a healthy
	// stats response is the fallback.
	if r := byTarget[targetActivity]; r.ok {
		var a activityResponse
		if err := json.Unmarshal(r.body, &a); err != nil {
			log.Printf("parse %s: %v", r.target, err)
		} else {
			renderActivity(b, a.effective())
		}
	} else if st != nil && st.ActiveModels != nil {
		renderActivity(b, st.ActiveModels.effective())
	}

	return b.String()
}

func sortedModels(u *usageResponse) []string {
	models := make([]string, 0, len(u.Models.byID))
	for m := range u.Models.byID {
		models = append(models, m)
	}
	sort.Strings(models)
	return models
}

// ---------------------------------------------------------------------------
// Pinned stats/activity/cache rendering (mapping documented in schemas.go)
// ---------------------------------------------------------------------------

// Pointer-field pickers: null/absent upstream fields omit the series.
func intP(p *int64) (string, bool) {
	if p != nil {
		return strconv.FormatInt(*p, 10), true
	}
	return "", false
}

func floatP(p *float64) (string, bool) {
	if p != nil {
		return fmtFloat(*p), true
	}
	return "", false
}

func boolP(p *bool) (string, bool) {
	if p == nil {
		return "", false
	}
	v := "0"
	if *p {
		v = "1"
	}
	return v, true
}

const counterResets = "Cumulative total; upstream persists (stats.json, explicit clears); increase() handles resets."

// Family help strings, named so metric tables stay under the line-length
// limit and each family's HELP text is single-sourced across its kind rows.
const (
	helpRequests = "Requests served. " + counterResets
	helpTokens   = "Tokens served per kind (prompt includes cached; cached is a subset; " +
		"served = prompt+completion). " + counterResets
	helpUptime           = "Seconds since oMLX server start; resets on restart."
	helpAvgPrefillTPS    = "Lifetime mean prefill throughput (tokens/s). GAUGE: lifetime mean; never use increase()."
	helpAvgGenerationTPS = "Lifetime mean generation throughput (tokens/s). GAUGE: lifetime mean; never use increase()."
	helpCacheEfficiency  = "Lifetime cache efficiency in percent (100*cached/prompt). GAUGE."
	helpAPIKeySet        = "1 when oMLX has an API key configured."
	helpServerInfo       = "Server identity (oMLX version, host, port) and engine versions as labels; value is always 1."
	helpKVHits           = "KV-cache lookup hits per model. " + counterResets
	helpKVMisses         = "KV-cache lookup misses per model. " + counterResets
	helpKVEvictions      = "KV-cache evictions per model. " + counterResets
	helpKVSaves          = "KV-cache saves per model. " + counterResets
	helpKVLoads          = "KV-cache loads per model. " + counterResets
	helpKVErrors         = "KV-cache errors per model. " + counterResets
	helpPrefixHits       = "Cumulative prefix-cache lookup hits per model. " + counterResets
	helpPrefixMisses     = "Cumulative prefix-cache lookup misses per model. " + counterResets
	helpPrefixSaved      = "Prompt tokens not re-prefilled thanks to the prefix cache, per model. " + counterResets
	helpKVIndexed        = "KV-cache blocks currently indexed per model. GAUGE."
	helpKVDisk           = "KV-cache on-disk cache bytes per model. GAUGE."
	helpKVHotBytes       = "KV-cache hot (RAM) tier size in bytes per model. GAUGE."
	helpKVHotEntries     = "KV-cache hot (RAM) tier entries per model. GAUGE."
	helpModelLoaded      = "1 for each model currently loaded in oMLX (presence gauges: absent model = no series)."
	helpModelPinned      = "1 when the model is pinned in memory."
	helpModelLoading     = "1 while the model is loading."
	helpModelMemory      = "Model memory footprint in bytes per model (actual|estimated). GAUGE."
	helpModelRequests    = "Requests per model (active|waiting). GAUGE: instantaneous queue state."
	helpModelIdle        = "Seconds the loaded model has been idle. GAUGE."
	helpModelTTL         = "Seconds until the loaded model is unloaded (null = no TTL). GAUGE."
	helpActiveRequests   = "Requests currently in flight across all models. GAUGE: instantaneous queue state."
	helpWaitingRequests  = "Requests currently queued across all models. GAUGE: instantaneous queue state."
	helpPoolBytes        = "oMLX model-memory pool in bytes (used|max). GAUGE."
	helpPressureBytes    = "Memory-pressure governor: usage and thresholds in bytes (current|soft|hard). GAUGE."
	helpPressureEnabled  = "1 when the memory-pressure governor is enabled."
	helpPressureLevel    = "Memory-pressure level info metric: the active level has value 1."
)

// sample is one series sample. The zero value of value/ok means "omit":
// null/absent upstream fields produce no line, never a zeroed one.
type sample struct {
	name, typ, help, labels, value string
}

// sampleSet collects samples, then flushes them grouped by family: all
// HELP/TYPE headers first (family order = first appearance), then samples.
type sampleSet struct{ items []sample }

func (s *sampleSet) add(name, typ, help, labels, value string, ok bool) {
	if !ok {
		return
	}
	s.items = append(s.items, sample{name: name, typ: typ, help: help, labels: labels, value: value})
}

func (s *sampleSet) flush(b *bytes.Buffer) {
	type hdr struct{ typ, help string }
	seen := map[string]hdr{}
	var order []string
	for _, x := range s.items {
		if h, dup := seen[x.name]; !dup {
			seen[x.name] = hdr{x.typ, x.help}
			order = append(order, x.name)
		} else if h.help == "" && x.help != "" {
			// The family's first sample may be a help-less continuation
			// (its kind was null-omitted); adopt the first non-empty help.
			seen[x.name] = hdr{h.typ, x.help}
		}
	}
	for _, name := range order {
		writeHeader(b, name, seen[name].typ, seen[name].help)
	}
	for _, x := range s.items {
		writeSample(b, x.name, x.labels, x.value)
	}
}

var statsScalars = []struct {
	name, typ, help, kind string
	pick                  func(*statsResponse) (string, bool)
}{
	{"omlx_requests_total", "counter", helpRequests, "",
		func(s *statsResponse) (string, bool) { return intP(s.TotalRequests) }},
	{"omlx_tokens_total", "counter", helpTokens, "prompt",
		func(s *statsResponse) (string, bool) { return intP(s.TotalPromptTokens) }},
	{"omlx_tokens_total", "counter", helpTokens, "completion",
		func(s *statsResponse) (string, bool) { return intP(s.TotalCompletionTokens) }},
	{"omlx_tokens_total", "counter", helpTokens, "cached",
		func(s *statsResponse) (string, bool) { return intP(s.TotalCachedTokens) }},
	{"omlx_uptime_seconds", "gauge", helpUptime, "",
		func(s *statsResponse) (string, bool) { return floatP(s.UptimeSeconds) }},
	{"omlx_avg_prefill_tps", "gauge", helpAvgPrefillTPS, "",
		func(s *statsResponse) (string, bool) { return floatP(s.AvgPrefillTPS) }},
	{"omlx_avg_generation_tps", "gauge", helpAvgGenerationTPS, "",
		func(s *statsResponse) (string, bool) { return floatP(s.AvgGenerationTPS) }},
	{"omlx_cache_efficiency", "gauge", helpCacheEfficiency, "",
		func(s *statsResponse) (string, bool) { return floatP(s.CacheEfficiency) }},
	{"omlx_api_key_set", "gauge", helpAPIKeySet, "",
		func(s *statsResponse) (string, bool) { return boolP(s.APIKeySet) }},
}

// serverInfoLabels builds the server_info label set; empty result omits the
// sample. version comes from the status target (empty omits the label).
// Unknown engines are skipped (bounded label set, see schemas.go).
func serverInfoLabels(st *statsResponse, version string) string {
	var parts []string
	if version != "" {
		parts = append(parts, `version="`+escapeLabelValue(version)+`"`)
	}
	if st.Host != "" {
		parts = append(parts, `host="`+escapeLabelValue(st.Host)+`"`)
	}
	if st.Port != nil {
		parts = append(parts, `port="`+strconv.FormatInt(*st.Port, 10)+`"`)
	}
	for _, e := range engineLabels {
		if info, ok := st.Engines[e.key]; ok && info.Version != "" {
			parts = append(parts, e.label+`="`+escapeLabelValue(info.Version)+`"`)
		}
	}
	return strings.Join(parts, ",")
}

var cacheModelMetrics = []struct {
	name, typ, help, kind string
	pick                  func(cacheModel) (string, bool)
}{
	{"omlx_kv_cache_hits_total", "counter", helpKVHits, "",
		func(m cacheModel) (string, bool) { return intP(m.Hits) }},
	{"omlx_kv_cache_misses_total", "counter", helpKVMisses, "",
		func(m cacheModel) (string, bool) { return intP(m.Misses) }},
	{"omlx_kv_cache_evictions_total", "counter", helpKVEvictions, "",
		func(m cacheModel) (string, bool) { return intP(m.Evictions) }},
	{"omlx_kv_cache_saves_total", "counter", helpKVSaves, "",
		func(m cacheModel) (string, bool) { return intP(m.Saves) }},
	{"omlx_kv_cache_loads_total", "counter", helpKVLoads, "",
		func(m cacheModel) (string, bool) { return intP(m.Loads) }},
	{"omlx_kv_cache_errors_total", "counter", helpKVErrors, "",
		func(m cacheModel) (string, bool) { return intP(m.Errors) }},
	{"omlx_prefix_cache_hits_total", "counter", helpPrefixHits, "",
		func(m cacheModel) (string, bool) { return intP(m.CacheRates.Cumulative.PrefixHits) }},
	{"omlx_prefix_cache_misses_total", "counter", helpPrefixMisses, "",
		func(m cacheModel) (string, bool) { return intP(m.CacheRates.Cumulative.PrefixMisses) }},
	{"omlx_prefix_tokens_saved_total", "counter", helpPrefixSaved, "",
		func(m cacheModel) (string, bool) { return intP(m.CacheRates.Cumulative.PrefixTokensSaved) }},
	{"omlx_kv_cache_indexed_blocks", "gauge", helpKVIndexed, "",
		func(m cacheModel) (string, bool) { return intP(m.IndexedBlocks) }},
	{"omlx_kv_cache_disk_bytes", "gauge", helpKVDisk, "used",
		func(m cacheModel) (string, bool) { return intP(m.TotalSizeBytes) }},
	{"omlx_kv_cache_disk_bytes", "gauge", helpKVDisk, "max",
		func(m cacheModel) (string, bool) { return intP(m.MaxSizeBytes) }},
	{"omlx_kv_cache_hot_bytes", "gauge", helpKVHotBytes, "",
		func(m cacheModel) (string, bool) { return intP(m.HotCacheSizeBytes) }},
	{"omlx_kv_cache_hot_entries", "gauge", helpKVHotEntries, "",
		func(m cacheModel) (string, bool) { return intP(m.HotCacheEntries) }},
}

// sortedUnique sorts by model ID and collapses duplicate IDs (last-wins), so
// a duplicate upstream entry can never emit a duplicate series (strict
// scrapers reject the entire exposition on duplicates).
func sortedUnique[T interface{ modelID() string }](ms []T) []T {
	out := make([]T, len(ms))
	copy(out, ms)
	sort.SliceStable(out, func(i, j int) bool { return out[i].modelID() < out[j].modelID() })
	dedup := out[:0]
	for i, m := range out {
		if i+1 < len(out) && out[i+1].modelID() == m.modelID() {
			continue // keep the last of each ID run
		}
		dedup = append(dedup, m)
	}
	return dedup
}

// renderStats emits the stats-target families: lifetime scalars, server_info,
// and the per-model KV-cache families.
func renderStats(b *bytes.Buffer, st *statsResponse, version string) {
	s := &sampleSet{}
	for _, m := range statsScalars {
		labels := ""
		if m.kind != "" {
			labels = `kind="` + m.kind + `"`
		}
		v, ok := m.pick(st)
		s.add(m.name, m.typ, m.help, labels, v, ok)
	}
	if labels := serverInfoLabels(st, version); labels != "" {
		s.add("omlx_server_info", "gauge", helpServerInfo, labels, "1", true)
	}
	if st.RuntimeCache != nil {
		models := sortedCacheModels(st.RuntimeCache.Models)
		for _, m := range cacheModelMetrics {
			for _, cm := range models {
				labels := `model="` + escapeLabelValue(cm.ID) + `"`
				if m.kind != "" {
					labels += `,kind="` + m.kind + `"`
				}
				v, ok := m.pick(cm)
				s.add(m.name, m.typ, m.help, labels, v, ok)
			}
		}
	}
	s.flush(b)
}

var activityModelMetrics = []struct {
	name, typ, help, kind string
	pick                  func(activityModel) (string, bool)
}{
	{"omlx_model_loaded", "gauge", helpModelLoaded, "",
		func(m activityModel) (string, bool) { return "1", true }},
	{"omlx_model_pinned", "gauge", helpModelPinned, "",
		func(m activityModel) (string, bool) { return boolP(m.Pinned) }},
	{"omlx_model_loading", "gauge", helpModelLoading, "",
		func(m activityModel) (string, bool) { return boolP(m.IsLoading) }},
	{"omlx_model_memory_bytes", "gauge", helpModelMemory, "actual",
		func(m activityModel) (string, bool) { return intP(m.ActualSize) }},
	{"omlx_model_memory_bytes", "gauge", helpModelMemory, "estimated",
		func(m activityModel) (string, bool) { return intP(m.EstimatedSize) }},
	{"omlx_model_requests", "gauge", helpModelRequests, "active",
		func(m activityModel) (string, bool) { return intP(m.ActiveRequests) }},
	{"omlx_model_requests", "gauge", helpModelRequests, "waiting",
		func(m activityModel) (string, bool) { return intP(m.WaitingRequests) }},
	{"omlx_model_idle_seconds", "gauge", helpModelIdle, "",
		func(m activityModel) (string, bool) { return floatP(m.IdleSeconds) }},
	{"omlx_model_ttl_remaining_seconds", "gauge", helpModelTTL, "",
		func(m activityModel) (string, bool) { return floatP(m.TTLRemainingSeconds) }},
}

func sortedCacheModels(ms []cacheModel) []cacheModel          { return sortedUnique(ms) }
func sortedActivityModels(ms []activityModel) []activityModel { return sortedUnique(ms) }

// renderActivity emits the live-state families from the activity target
// (queue totals, memory pool/pressure, per-model gauges). All activity
// fields can shrink: gauges only.
func renderActivity(b *bytes.Buffer, a *activityResponse) {
	s := &sampleSet{}
	addI := func(name, typ, help, labels string, p *int64) {
		v, ok := intP(p)
		s.add(name, typ, help, labels, v, ok)
	}
	addB := func(name, typ, help, labels string, p *bool) {
		v, ok := boolP(p)
		s.add(name, typ, help, labels, v, ok)
	}
	addI("omlx_active_requests", "gauge", helpActiveRequests, "", a.TotalActiveRequests)
	addI("omlx_waiting_requests", "gauge", helpWaitingRequests, "", a.TotalWaitingRequests)
	addI("omlx_model_memory_pool_bytes", "gauge", helpPoolBytes, "kind=\"used\"", a.ModelMemoryUsed)
	addI("omlx_model_memory_pool_bytes", "gauge", helpPoolBytes, "kind=\"max\"", a.ModelMemoryMax)
	if a.MemoryPressure != nil {
		mp := a.MemoryPressure
		addI("omlx_memory_pressure_bytes", "gauge", helpPressureBytes, `level="current"`, mp.CurrentBytes)
		addI("omlx_memory_pressure_bytes", "gauge", helpPressureBytes, `level="soft"`, mp.SoftBytes)
		addI("omlx_memory_pressure_bytes", "gauge", helpPressureBytes, `level="hard"`, mp.HardBytes)
		addB("omlx_memory_pressure_enabled", "gauge", helpPressureEnabled, "", mp.Enabled)
		if mp.PressureLevel != "" {
			s.add("omlx_memory_pressure", "gauge", helpPressureLevel,
				`level="`+escapeLabelValue(mp.PressureLevel)+`"`, "1", true)
		}
	}
	models := sortedActivityModels(a.Models)
	for _, m := range activityModelMetrics {
		for _, am := range models {
			labels := `model="` + escapeLabelValue(am.ID) + `"`
			if m.kind != "" {
				labels += `,kind="` + m.kind + `"`
			}
			v, ok := m.pick(am)
			s.add(m.name, m.typ, m.help, labels, v, ok)
		}
	}
	s.flush(b)
}
