// Command mock-omlx is a loopback-only mock of oMLX's admin API for the
// omlx-exporter smoke test (127.0.0.1:18000 by default).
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

const modelsJSON = `{"gpt-oss-20b":{
	"requests":50,"prompt_tokens":60000,"completion_tokens":8000,"total_tokens":68000,"cached_tokens":0,
	"prefill_seconds":null,"generation_seconds":null,"request_seconds":null,"timed_requests":0,
	"cache_efficiency":null,"generation_tps":null,"prefill_tps":null,"average_request_seconds":null},
 "llama-3.1-70b":{
	"requests":40,"prompt_tokens":70000,"completion_tokens":10000,"total_tokens":80000,"cached_tokens":30000,
	"prefill_seconds":120.5,"generation_seconds":610.25,"request_seconds":780.0,"timed_requests":38,
	"cache_efficiency":0.4286,"generation_tps":16.386,"prefill_tps":580.9,"average_request_seconds":20.53},
 "qwen3-32b \"special\"/slash":{
	"requests":60,"prompt_tokens":50000,"completion_tokens":6000,"total_tokens":56000,"cached_tokens":30000,
	"prefill_seconds":60.0,"generation_seconds":390.0,"request_seconds":450.75,"timed_requests":58,
	"cache_efficiency":0.6,"generation_tps":15.385,"prefill_tps":833.33,"average_request_seconds":7.77}}`

const usageFmt = `{"enabled":true,"range":%q,"totals":{
	"requests":150,"prompt_tokens":180000,"completion_tokens":24000,"total_tokens":204000,"cached_tokens":60000,
	"prefill_seconds":300.0,"generation_seconds":1200.0,"request_seconds":1600.5,"timed_requests":140,
	"cache_efficiency":0.3333,"generation_tps":20.0,"prefill_tps":600.0,"average_request_seconds":11.43},
 "models":%s}`

// UNDOCUMENTED upstream shapes -- placeholder bodies ONLY, used by the
// exporter for target_up availability gauges and by --dump for later schema
// pinning (see TODO(pinned-cumulative-mapping) in main.go). Do not treat the
// field names below as upstream truth.
const (
	statsBody      = `{"mock":true,"scope":"alltime","note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning","requests_total":12345,"tokens_total":9876543,"uptime_seconds":3600000}`
	activityBody   = `{"mock":true,"note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning","active_requests":2,"queue_depth":0}`
	serverInfoBody = `{"mock":true,"note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning","host":"127.0.0.1","port":18000,"aliases":["localhost","127.0.0.1"]}`
	deviceInfoBody = `{"mock":true,"note":"UNDOCUMENTED upstream shape; placeholder for --dump schema pinning","chip":"Mock Silicon","memory_gb":999}`
	notFoundBody   = `{"detail":"not found"}`
	notAuthedBody  = `{"detail":"not authenticated"}`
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
		models = "{}"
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
		writeJSON(w, http.StatusOK, activityBody)
	}))
	mux.HandleFunc("/admin/api/server-info", requireAuth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, serverInfoBody)
	}))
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
