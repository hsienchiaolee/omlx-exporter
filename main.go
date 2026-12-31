// Command omlx-exporter is a small Prometheus exporter for oMLX, a local LLM
// server. It polls oMLX's admin API over loopback using the MAIN API key and
// exposes only GET /metrics.
//
// Security posture:
//   - All oMLX polling targets must be loopback (the main key is sent as a
//     bearer token; it must never leave the machine).
//   - The main API key comes from the environment (OMLX_ADMIN_KEY), the
//     macOS Keychain (generic password, service "omlx-exporter"), or a file
//     (OMLX_ADMIN_KEY_FILE); it is never taken from process args and never
//     logged.
//   - Access control for /metrics is the network itself: it listens on the
//     private LAN/VPN by default; there is no auth on /metrics.
//   - Opt-in provider pricing (--prices, off by default) is the ONLY
//     external egress: unauthenticated https, no redirects, no credentials
//     (prices.go).
//
// Layout: config.go (settings + key sources), schemas.go (upstream shapes),
// scrape.go (fetch), prices.go (opt-in pricing), render.go (text format),
// main.go (flags + server).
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
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// build is stamped at build time via
// -ldflags "-X main.build=$(git rev-parse --short HEAD)".
var build = "dev"

// version is stamped at build time via
// -ldflags "-X main.version=$(git describe --tags --always --dirty)".
var version = ""

// versionString resolves, in order: the ldflags stamp, the module version
// embedded by "go install" (a tagged build reports its tag; a local build
// reports "(devel)"), then the development build stamp. Stamps are stored
// without the leading "v" so release builds print a bare version.
func versionString() string {
	if version != "" {
		return strings.TrimPrefix(version, "v")
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev-" + build
}

const (
	// windowToday is the window label value for the range=today response.
	windowToday = "today"

	targetUsageWindow  = "usage-window"
	targetUsageToday   = "usage-today"
	targetStatsAlltime = "stats-alltime"
	targetActivity     = "activity"
	targetStatus       = "status"
)

// ---------------------------------------------------------------------------
// Server
// ---------------------------------------------------------------------------

func serve(c config, key string, prices *priceStore) http.Handler {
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
		if prices != nil {
			var pb bytes.Buffer
			renderPrices(&pb, prices.snapshot())
			io.WriteString(w, pb.String())
		}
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
	"status":      "/api/status",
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
	listen := flag.String("listen", "",
		"address to listen on for GET /metrics (private LAN/VPN is the access control); default 0.0.0.0:9101")
	omlx := flag.String("omlx", "",
		"oMLX base URL; MUST be loopback (the main key is sent to it); default http://127.0.0.1:8000")
	window := flag.String("window", "",
		"usage window to poll, passed to range= (e.g. 24h, 7d, 90d); becomes the window label; default 90d")
	timeout := flag.Duration("timeout", 0, "per-scrape upstream fetch timeout; default 10s")
	keychainService := flag.String("keychain-service", "",
		"macOS Keychain service name for the main API key; default omlx-exporter")
	prices := flag.String("prices", "",
		"provider price poller (the only external egress; off by default): openrouter")
	priceModels := flag.String("price-models", "",
		"comma-separated price slugs to export (required with --prices), e.g. anthropic/claude-opus-5.5,openai/gpt-6-sol")
	pricesInterval := flag.Duration("prices-interval", 0,
		"price refresh interval; default 24h")
	dump := flag.String("dump", "",
		"print raw pretty JSON for usage|today|stats|activity|status|server-info|device-info and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(versionString())
		return
	}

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
			log.Fatalf("unsupported -dump %q (want usage|today|stats|activity|status|server-info|device-info)", *dump)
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
	c := config{
		listen:  pick(*listen, fc.Listen, "0.0.0.0:9101"),
		base:    base,
		window:  pick(*window, fc.Window, "90d"),
		timeout: timeoutVal,
	}

	// Opt-in pricing cascade: flags > config file > off/24h.
	c.prices = strings.ToLower(pick(*prices, fc.Prices))
	if c.prices != "" && c.prices != "openrouter" {
		log.Fatalf("unsupported --prices %q (want openrouter; empty = off)", c.prices)
	}
	c.priceModels = parsePriceModels(*priceModels, fc.PriceModels)
	if c.prices != "" && len(c.priceModels) == 0 {
		log.Fatalf("--prices %s requires --price-models (comma-separated slugs)", c.prices)
	}
	if _, err := pricesEndpoint(); err != nil {
		log.Fatal(err)
	}
	intervalVal := *pricesInterval
	fromFile := false
	if intervalVal == 0 && fc.PricesInterval != "" {
		d, err := time.ParseDuration(fc.PricesInterval)
		if err != nil {
			log.Fatalf("config pricesInterval %q: %v", fc.PricesInterval, err)
		}
		intervalVal, fromFile = d, true
	}
	if intervalVal < 0 {
		if fromFile {
			log.Fatalf("config pricesInterval %q: must be positive", fc.PricesInterval)
		}
		log.Fatalf("--prices-interval must be positive (got %s)", intervalVal)
	}
	c.pricesInterval = intervalVal
	if c.pricesInterval == 0 {
		c.pricesInterval = 24 * time.Hour
	}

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

	store := &priceStore{}
	if c.prices != "" {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go refreshPricesLoop(ctx, c, store)
		log.Printf("prices: provider=%s interval=%s slugs=%d (external egress, unauthenticated https)",
			c.prices, c.pricesInterval, len(c.priceModels))
	}
	server := &http.Server{
		Addr:              c.listen,
		Handler:           serve(c, key, store),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("omlx-exporter listening on %s (omlx=%s window=%s timeout=%s build=%s)",
		c.listen, c.base, c.window, c.timeout, build)
	log.Fatal(server.ListenAndServe())
}

// parsePriceModels merges flag (comma-separated) and config-file slug lists;
// flags win entirely when present. Whitespace is trimmed, empties dropped.
func parsePriceModels(flagValue string, fileValue []string) []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if flagValue != "" {
		for _, s := range strings.Split(flagValue, ",") {
			add(s)
		}
		return out
	}
	for _, s := range fileValue {
		add(s)
	}
	return out
}
