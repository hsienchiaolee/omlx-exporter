package main

// ---------------------------------------------------------------------------
// Upstream schemas
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
)

// usageResponse models GET /admin/api/usage?range=<window>, documented in
// oMLX's docs/usage-analytics.md. Null speed fields mean "omit the series",
// not zero; numeric fields absent from JSON decode as 0.
type usageResponse struct {
	Enabled *bool          `json:"enabled"`
	Range   string         `json:"range"`
	Totals  usageAggregate `json:"totals"`
	Models  usageModels    `json:"models"`
}

// usageModels accepts both observed upstream shapes for the "models" field:
// the documented map keyed by canonical model ID, and the array of
// {model_id, ...} entries observed live from oMLX 0.8.x (2026-12).
type usageModels struct {
	byID map[string]usageAggregate
}

func (m *usageModels) UnmarshalJSON(b []byte) error {
	var mp map[string]usageAggregate
	if err := json.Unmarshal(b, &mp); err == nil {
		m.byID = mp
		return nil
	}
	var arr []struct {
		ModelID string `json:"model_id"`
		usageAggregate
	}
	if err := json.Unmarshal(b, &arr); err != nil {
		return fmt.Errorf("\"models\" is neither a map keyed by model ID (documented) " +
			"nor an array of {model_id,...} (observed live)")
	}
	m.byID = make(map[string]usageAggregate, len(arr))
	for _, e := range arr {
		if e.ModelID == "" {
			continue // live shape is undocumented: never emit model="" series
		}
		m.byID[e.ModelID] = e.usageAggregate
	}
	return nil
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
// Pinned cumulative mapping (was TODO(pinned-cumulative-mapping))
// ---------------------------------------------------------------------------
// stats?scope=alltime and activity shapes below were pinned 2026-12 from
// live `--dump` captures (stats: oMLX 0.8.x; activity: the 0.8.x flat form and
// the newer nested `active_models` envelope — see activityResponse); endpoints
// are undocumented upstream. Field classification rule (invariant): a field is
// decoded as a counter (TYPE counter, *_total) only when captures prove it
// never decreases between scrapes (cumulative totals; upstream persists them
// in ~/.omlx/stats.json with explicit clear controls; increase() handles any
// reset). Anything that can shrink is a gauge;
// null/absent fields omit their series, never zero. Re-capture after major
// oMLX upgrades to detect schema drift.

// statusResponse models GET /api/status (the main-API lightweight status
// endpoint, authenticated with the same main API key). Only the version is
// decoded: a static identity string (upstream omlx/_version.py, verified
// against oMLX source 2026-12). Absent/empty version omits the label.
type statusResponse struct {
	Version string `json:"version"`
}

// statsResponse models GET /admin/api/stats?scope=alltime.
type statsResponse struct {
	TotalRequests         *int64                `json:"total_requests"`
	TotalPromptTokens     *int64                `json:"total_prompt_tokens"`
	TotalCompletionTokens *int64                `json:"total_completion_tokens"`
	TotalCachedTokens     *int64                `json:"total_cached_tokens"`
	CacheEfficiency       *float64              `json:"cache_efficiency"` // percent, = 100*cached/prompt
	AvgPrefillTPS         *float64              `json:"avg_prefill_tps"`
	AvgGenerationTPS      *float64              `json:"avg_generation_tps"`
	UptimeSeconds         *float64              `json:"uptime_seconds"`
	Host                  string                `json:"host"`
	Port                  *int64                `json:"port"`
	APIKeySet             *bool                 `json:"api_key_set"`
	Engines               map[string]engineInfo `json:"engines"`
	// Same subtree as the activity target; the activity target wins.
	ActiveModels *activityResponse `json:"active_models"`
	RuntimeCache *runtimeCache     `json:"runtime_cache"`
}

type engineInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// engineLabels pins known engine keys to server_info label names. Unknown
// engine keys are ignored so the label set stays bounded across upgrades.
var engineLabels = []struct{ key, label string }{
	{"mlx", "engine_mlx_version"},
	{"mlx-lm", "engine_mlx_lm_version"},
	{"mlx-vlm", "engine_mlx_vlm_version"},
	{"mlx-embeddings", "engine_mlx_embeddings_version"},
	{"mlx-audio", "engine_mlx_audio_version"},
}

// activityResponse models GET /admin/api/activity: live model/queue/memory
// state (all of it can shrink -> gauges only). Two envelope shapes observed:
// oMLX 0.8.x serves the fields flat at top level; newer builds (live capture
// 2026-12) nest the identical object under "active_models", mirroring the
// stats field. Both decode; effective() picks the payload.
type activityResponse struct {
	Models               []activityModel `json:"models"`
	ModelMemoryUsed      *int64          `json:"model_memory_used"`
	ModelMemoryMax       *int64          `json:"model_memory_max"`
	MemoryPressure       *memoryPressure `json:"memory_pressure"`
	TotalActiveRequests  *int64          `json:"total_active_requests"`
	TotalWaitingRequests *int64          `json:"total_waiting_requests"`
	// ActiveModels is the newer nested envelope, not the stats subtree.
	ActiveModels *activityResponse `json:"active_models"`
}

// effective returns the payload to render: the nested envelope when it
// carries data (newer builds), else the flat fields (0.8.x captures). An
// empty nested envelope ({} — e.g. an encoder emitting a nil sub-struct)
// must not shadow valid flat fields; a bounded unwrap also survives
// double-nested payloads. "models":[] counts as data: nested, genuinely idle.
func (a *activityResponse) effective() *activityResponse {
	for n, depth := a.ActiveModels, 0; n != nil && depth < 2; n, depth = n.ActiveModels, depth+1 {
		if n.hasData() {
			return n
		}
	}
	return a
}

func (a *activityResponse) hasData() bool {
	return a.Models != nil || a.ModelMemoryUsed != nil || a.ModelMemoryMax != nil ||
		a.MemoryPressure != nil || a.TotalActiveRequests != nil || a.TotalWaitingRequests != nil
}

type activityModel struct {
	ID                  string   `json:"id"`
	EstimatedSize       *int64   `json:"estimated_size"`
	ActualSize          *int64   `json:"actual_size"`
	Pinned              *bool    `json:"pinned"`
	IsLoading           *bool    `json:"is_loading"`
	ActiveRequests      *int64   `json:"active_requests"`
	WaitingRequests     *int64   `json:"waiting_requests"`
	IdleSeconds         *float64 `json:"idle_seconds"`
	TTLRemainingSeconds *float64 `json:"ttl_remaining_seconds"`
}

func (m activityModel) modelID() string { return m.ID }
func (m cacheModel) modelID() string    { return m.ID }

type memoryPressure struct {
	Enabled       *bool  `json:"enabled"`
	CurrentBytes  *int64 `json:"current_bytes"`
	SoftBytes     *int64 `json:"soft_bytes"`
	HardBytes     *int64 `json:"hard_bytes"`
	PressureLevel string `json:"pressure_level"`
}

// runtimeCache is the stats.runtime_cache subtree: per-model KV-cache
// counters (cumulative since server start) plus size gauges. Deep
// diagnostics (windows, staging, snapshots) are intentionally not decoded.
type runtimeCache struct {
	Models []cacheModel `json:"models"`
}

type cacheModel struct {
	ID                string `json:"id"`
	Hits              *int64 `json:"hits"`
	Misses            *int64 `json:"misses"`
	Evictions         *int64 `json:"evictions"`
	Saves             *int64 `json:"saves"`
	Loads             *int64 `json:"loads"`
	Errors            *int64 `json:"errors"`
	IndexedBlocks     *int64 `json:"indexed_blocks"`
	TotalSizeBytes    *int64 `json:"total_size_bytes"`
	MaxSizeBytes      *int64 `json:"max_size_bytes"`
	HotCacheSizeBytes *int64 `json:"hot_cache_size_bytes"`
	HotCacheEntries   *int64 `json:"hot_cache_entries"`
	CacheRates        struct {
		Cumulative struct {
			PrefixHits        *int64 `json:"prefix_hits"`
			PrefixMisses      *int64 `json:"prefix_misses"`
			PrefixTokensSaved *int64 `json:"prefix_tokens_saved"`
		} `json:"cumulative"`
	} `json:"cache_rates"`
}
