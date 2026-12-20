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
