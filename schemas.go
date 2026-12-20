package main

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
