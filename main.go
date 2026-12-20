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
//
// Layout: config.go (settings + key sources), schemas.go (upstream shapes),
// scrape.go (fetch), render.go (text format), main.go (flags + server).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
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
// Server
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
