// Command mock-omlx is a loopback-only mock of oMLX's admin API and main-API
// status endpoint for the omlx-exporter smoke test (127.0.0.1:18000 by
// default).
//
// Responses are hand-written raw JSON literals, deliberately NOT built from
// the exporter's Go types, so the fixture stays an independent
// implementation of the contract in oMLX's docs/usage-analytics.md.
//
// Env:
//
//	MOCK_PORT=18000         listen port
//	MOCK_EMPTY_MODELS=1     serve an empty "models" map (exposition edge case)
//
// Every endpoint requires "Authorization: Bearer test-admin-key" (the smoke
// test exports it as OMLX_ADMIN_KEY); anything else gets 401, like real
// /admin/api/* with a subkey.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
)

const adminKey = "test-admin-key"

// modelsJSON uses the array-of-{model_id} usage shape observed live (2026-12,
// oMLX 0.8.x); the exporter also decodes the documented map form (unit-pinned
// by the golden). Values are smoke-pinned contract.
const modelsJSON = `[{"model_id":"gpt-oss-20b",
	"requests":50,"prompt_tokens":60000,"completion_tokens":8000,"total_tokens":68000,"cached_tokens":0,
	"prefill_seconds":null,"generation_seconds":null,"request_seconds":null,"timed_requests":0,
	"cache_efficiency":null,"generation_tps":null,"prefill_tps":null,"average_request_seconds":null},
 {"model_id":"llama-3.1-70b",
	"requests":40,"prompt_tokens":70000,"completion_tokens":10000,"total_tokens":80000,"cached_tokens":30000,
	"prefill_seconds":120.5,"generation_seconds":610.25,"request_seconds":780.0,"timed_requests":38,
	"cache_efficiency":0.4286,"generation_tps":16.386,"prefill_tps":580.9,"average_request_seconds":20.53},
 {"model_id":"qwen3-32b \"special\"/slash",
	"requests":60,"prompt_tokens":50000,"completion_tokens":6000,"total_tokens":56000,"cached_tokens":30000,
	"prefill_seconds":60.0,"generation_seconds":390.0,"request_seconds":450.75,"timed_requests":58,
	"cache_efficiency":0.6,"generation_tps":15.385,"prefill_tps":833.33,"average_request_seconds":7.77}]`

const usageFmt = `{"enabled":true,"range":%q,"totals":{
	"requests":150,"prompt_tokens":180000,"completion_tokens":24000,"total_tokens":204000,"cached_tokens":60000,
	"prefill_seconds":300.0,"generation_seconds":1200.0,"request_seconds":1600.5,"timed_requests":140,
	"cache_efficiency":0.3333,"generation_tps":20.0,"prefill_tps":600.0,"average_request_seconds":11.43},
 "models":%s}`

// Pinned fixtures: statsBody carries the 0.8.x shape; activityBody carries the
// newer nested envelope (the 0.8.x flat form is pinned by the golden and
// TestRenderActivityEnvelopeForms). Field mapping in schemas.go; values are
// smoke-pinned contract, see AGENTS.md. serverInfoBody/deviceInfoBody are
// capture-only placeholders for --dump (the exporter does not decode them).
// upstream shapes are undocumented: do not treat the field names below as
// upstream truth.
const (
	// activityCore is the shared activity subtree (live models, memory pool,
	// pressure, queue totals). The activity endpoint serves it nested under
	// "active_models" (newer upstream shape; the stats endpoint embeds the
	// identical object there too, and oMLX 0.8.x served activity flat —
	// flat form is unit-pinned in schema tests). Single-sourced to prevent
	// fixture drift.
	activityCore = `"models":[
	   {"id":"gpt-oss-20b","estimated_size":4000,"actual_size":3000,"pinned":false,
	    "is_loading":false,"active_requests":0,"waiting_requests":0,
	    "idle_seconds":null,"ttl_remaining_seconds":60.5},
	   {"id":"llama-3.1-70b","estimated_size":200000,"actual_size":100000,"pinned":true,
	    "is_loading":true,"active_requests":2,"waiting_requests":1,
	    "idle_seconds":1.5,"ttl_remaining_seconds":null}],
	 "model_memory_used":43000,"model_memory_max":1000000,
	 "memory_pressure":{"enabled":true,"current_bytes":43000,"soft_bytes":800000,
	  "hard_bytes":900000,"pressure_level":"ok"},
	 "total_active_requests":2,"total_waiting_requests":1`

	statsBody = `{"mock":true,"scope":"alltime",
	 "note":"pinned fixture: shape captured 2026-12 from live oMLX 0.8.x; values are smoke-pinned contract",
	 "total_requests":4321,"total_prompt_tokens":1000000,"total_completion_tokens":25000,"total_cached_tokens":900000,
	 "cache_efficiency":90.5,"avg_prefill_tps":600.5,"avg_generation_tps":40.25,"uptime_seconds":3600.5,
	 "scheme":"http","host":"127.0.0.1","port":18000,"api_key_set":true,"cli_prefix":"omlx",
	 "engines":{
	   "mlx":{"name":"mlx","version":"0.31.0"},
	   "mlx-lm":{"name":"mlx-lm","version":"0.26.1"},
	   "mlx-vlm":{"name":"mlx-vlm","version":"1.9.9"},
	   "mlx-embeddings":{"name":"mlx-embeddings","version":"0.1.0"},
	   "mlx-audio":{"name":"mlx-audio","version":"0.6.0"}},
	 "active_models":{` + activityCore + `},
	 "runtime_cache":{"models":[
	   {"id":"llama-3.1-70b","hits":2860,"misses":4,"evictions":100,"saves":219,"loads":2860,"errors":0,
	    "indexed_blocks":102,"total_size_bytes":138750463464,"max_size_bytes":214748364800,
	    "hot_cache_size_bytes":8385913728,"hot_cache_entries":39,
	    "cache_rates":{"windows":{"5m":{"prefix_hit_rate":1.0}},
	     "cumulative":{"prefix_hits":196,"prefix_misses":2,"prefix_tokens_saved":22574352}}},
	   {"id":"qwen3-32b \"special\"/slash","hits":10,"misses":1,"evictions":0,"saves":2,"loads":10,"errors":0,
	    "indexed_blocks":1,"total_size_bytes":100,"max_size_bytes":200,
	    "hot_cache_size_bytes":10,"hot_cache_entries":1,
	    "cache_rates":{"cumulative":{"prefix_hits":3,"prefix_misses":1,"prefix_tokens_saved":4096}}}]}}`
	activityBody = `{"mock":true,
	 "note":"pinned fixture: nested envelope captured 2026-12 from live oMLX; values are smoke-pinned contract",
	 "active_models":{` + activityCore + `}}`
	statusBody = `{"mock":true,
	 "note":"pinned fixture: shape from upstream GET /api/status (omlx/server.py); values are smoke-pinned",
	 "status":"ok","version":"0.8.10","uptime_seconds":3600.5,
	 "models_discovered":3,"models_loaded":2,"models_loading":0,
	 "loaded_models":["llama-3.1-70b","gpt-oss-20b"],
	 "total_requests":4321,"active_requests":2,"waiting_requests":1,
	 "total_prompt_tokens":1000000,"total_completion_tokens":25000,"total_cached_tokens":900000,
	 "cache_efficiency":90.5,"avg_prefill_tps":600.5,"avg_generation_tps":40.25}`
	serverInfoBody = `{"mock":true,"host":"127.0.0.1","port":18000,
	 "note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning",
	 "aliases":["localhost","127.0.0.1"]}`
	pricesBody = `{"mock":true,
	 "note":"pinned fixture: OpenRouter /api/v1/models public pricing shape; smoke-pinned",
	 "data":[
	   {"id":"anthropic/claude-opus-5.5","pricing":{"prompt":"0.000004","completion":"0.00002",
	    "input_cache_read":"0.0000002","input_cache_write":"0.000005"}},
	   {"id":"openai/gpt-6-sol","pricing":{"prompt":"0.000002","completion":"0.00001",
	    "input_cache_read":"0.0000002"}},
	   {"id":"anthropic/claude-opus-5.5:free","pricing":{"prompt":"0","completion":"0"}},
	   {"id":"openrouter/auto","pricing":{"prompt":"-1","completion":"-1"}}]}`
	deviceInfoBody = `{"mock":true,"chip":"Mock Silicon","memory_gb":999,
	 "note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning"}`
	notFoundBody  = `{"detail":"not found"}`
	notAuthedBody = `{"detail":"not authenticated"}`
)

func writeJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	io.WriteString(w, body)
}

func requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+adminKey {
			writeJSON(w, http.StatusUnauthorized, notAuthedBody)
			return
		}
		next(w, r)
	}
}

func usageHandler(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "today"
	}
	models := modelsJSON
	if os.Getenv("MOCK_EMPTY_MODELS") == "1" {
		models = "[]"
	}
	writeJSON(w, http.StatusOK, fmt.Sprintf(usageFmt, rng, models))
}

func main() {
	port := 18000
	if v := os.Getenv("MOCK_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil {
			log.Fatalf("bad MOCK_PORT %q: %v", v, err)
		}
		port = p
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/api/usage", requireAuth(usageHandler))
	mux.HandleFunc("/admin/api/stats", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, statsBody)
	}))
	mux.HandleFunc("/admin/api/activity", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		if os.Getenv("MOCK_ACTIVITY_FAIL") == "1" {
			writeJSON(w, http.StatusServiceUnavailable, notFoundBody)
			return
		}
		writeJSON(w, http.StatusOK, activityBody)
	}))
	mux.HandleFunc("/api/status", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, statusBody)
	}))
	mux.HandleFunc("/admin/api/server-info", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, serverInfoBody)
	}))
	// OpenRouter pricing endpoint (public API: unauthenticated by shape).
	mux.HandleFunc("/api/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, pricesBody)
	})
	mux.HandleFunc("/admin/api/device-info", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, deviceInfoBody)
	}))
	mux.HandleFunc("/", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, notFoundBody)
	}))
	addr := "127.0.0.1:" + strconv.Itoa(port)
	log.Printf("mock-omlx listening on http://%s (key: %s)", addr, adminKey)
	log.Fatal(http.ListenAndServe(addr, mux))
}
