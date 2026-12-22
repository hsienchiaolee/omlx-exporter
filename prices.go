package main

// Opt-in provider pricing: the ONLY external egress in the exporter, off by
// default so the loopback-only posture is the shipped default. When enabled
// (--prices openrouter), the pinned model-price endpoint is fetched at
// startup and on an interval; results render as gauges. Fetch rules: https
// required for non-loopback (loopback http is the test-hook allowance,
// mirroring the keychain stub pattern), redirects are never followed, the
// body is capped, no credentials are sent, and only allowlisted slugs are
// exported (exact id match, so :batch variants appear only when listed).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"
)

// pricesURLEnv overrides the price endpoint for tests (loopback http hook);
// unset in production.
const pricesURLEnv = "OMLX_PRICES_URL"

var openRouterModelsURL = "https://openrouter.ai/api/v1/models"

// priceDirections is the fixed render order for the direction label.
var priceDirections = []string{"input", "cache_read", "cache_write", "output"}

// Refresh failure retries per cycle on this ladder (~80 min coverage,
// sized for egress-not-ready-at-boot); after exhaustion the loop falls back
// to the normal interval (no hot loop on a permanent failure; the refresh-
// timestamp metric exposes staleness). Jitter is deliberately absent: one
// instance polling a public API at day cadence has no thundering herd.
var pricesRetryLadder = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour,
}

type priceRow struct {
	model, direction, value string
}

// priceSnapshot is one immutable render input.
type priceSnapshot struct {
	provider string
	rows     []priceRow // sorted by model, then priceDirections order
	at       time.Time  // last successful refresh
}

// priceStore holds the latest snapshot behind a mutex; nil snapshot = no
// successful fetch yet (families omitted entirely).
type priceStore struct {
	mu   sync.Mutex
	snap *priceSnapshot
}

func (s *priceStore) set(snap *priceSnapshot) {
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
}

func (s *priceStore) snapshot() *priceSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

// openRouterModels is the pinned shape of GET /api/v1/models (public, no
// auth). pricing values are USD-per-token decimal strings; per-request
// overrides and extra fee fields are ignored (documented limitation).
type openRouterModels struct {
	Data []struct {
		ID      string `json:"id"`
		Pricing struct {
			Prompt     *string `json:"prompt"`
			CacheRead  *string `json:"input_cache_read"`
			CacheWrite *string `json:"input_cache_write"`
			Completion *string `json:"completion"`
		} `json:"pricing"`
	} `json:"data"`
}

// validatePricesURL: https-only for real endpoints; http allowed only on
// loopback so tests (and the smoke OMLX_PRICES_URL hook) can serve fixtures.
// Mirrors validateLoopback's hygiene: no userinfo, no arbitrary schemes.
func validatePricesURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse prices URL: %w", err)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		isLoopback := (ip != nil && ip.IsLoopback()) || loopbackHosts[host]
		if !isLoopback {
			return "", fmt.Errorf("prices URL %q: http is allowed only for loopback (tests); use https", raw)
		}
	default:
		return "", fmt.Errorf("prices URL %q: scheme must be https", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("prices URL must not contain userinfo")
	}
	if u.Host == "" {
		return "", fmt.Errorf("prices URL %q: missing host", raw)
	}
	return raw, nil
}

func pricesEndpoint() (string, error) {
	if v := os.Getenv(pricesURLEnv); v != "" {
		return validatePricesURL(v)
	}
	return openRouterModelsURL, nil
}

// parseOpenRouterPrices converts the pinned payload to per-million-token
// rows for the allowlisted slugs (exact id match). Negative and non-finite
// prices (router meta-models, hostile payloads) are skipped; duplicate ids
// collapse last-wins — every family obeys render.go's dedup invariant, a
// duplicate label set makes strict scrapers reject the whole exposition.
// Missing directions omit their row.
func parseOpenRouterPrices(body []byte, allow []string, at time.Time) (*priceSnapshot, error) {
	var m openRouterModels
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("parse prices payload: %w", err)
	}
	want := make(map[string]bool, len(allow))
	for _, s := range allow {
		want[s] = true
	}
	last := make(map[string]int, len(m.Data))
	for i, mm := range m.Data {
		last[mm.ID] = i
	}
	snap := &priceSnapshot{provider: "openrouter", at: at}
	for i, mm := range m.Data {
		if !want[mm.ID] || last[mm.ID] != i {
			continue
		}
		delete(want, mm.ID)
		for _, d := range priceDirections {
			var raw *string
			switch d {
			case "input":
				raw = mm.Pricing.Prompt
			case "cache_read":
				raw = mm.Pricing.CacheRead
			case "cache_write":
				raw = mm.Pricing.CacheWrite
			case "output":
				raw = mm.Pricing.Completion
			}
			if raw == nil {
				continue
			}
			v, err := strconv.ParseFloat(*raw, 64)
			if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				continue // "-1" routers, malformed, negatives, non-finite
			}
			snap.rows = append(snap.rows, priceRow{
				model: mm.ID, direction: d,
				value: fmt.Sprintf("%.10g", v*1e6), // USD/token -> USD/million
			})
		}
	}
	sort.SliceStable(snap.rows, func(i, j int) bool {
		if snap.rows[i].model != snap.rows[j].model {
			return snap.rows[i].model < snap.rows[j].model
		}
		return directionIndex(snap.rows[i].direction) < directionIndex(snap.rows[j].direction)
	})
	if len(snap.rows) == 0 {
		return nil, fmt.Errorf("prices payload matched none of the %d allowlisted slugs", len(allow))
	}
	return snap, nil
}

func directionIndex(d string) int {
	for i, x := range priceDirections {
		if x == d {
			return i
		}
	}
	return len(priceDirections)
}

// fetchPrices performs one public (unauthenticated) price fetch. Redirects
// are never followed; the body cap protects against a hostile host.
func fetchPrices(ctx context.Context, client *http.Client, endpoint string, allow []string) (*priceSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prices fetch: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBodyBytes {
		return nil, fmt.Errorf("prices payload exceeds %d MiB", maxBodyBytes>>20)
	}
	return parseOpenRouterPrices(body, allow, time.Now())
}

// refreshPricesLoop fetches immediately, then on interval. Failures are
// retried per pricesRetryLadder, logged, and never fatal: stale/absent
// price series are the documented degradation and the dashboard is the
// judge.
func refreshPricesLoop(ctx context.Context, c config, store *priceStore) {
	endpoint, err := pricesEndpoint()
	if err != nil {
		log.Printf("prices: %v", err)
		return
	}
	client := &http.Client{
		Timeout:       c.timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	run := func() {
		for attempt := 0; ; attempt++ {
			if attempt > 0 {
				d := pricesRetryLadder[attempt-1]
				log.Printf("prices: retry %d/%d in %s", attempt, len(pricesRetryLadder), d)
				select {
				case <-ctx.Done():
					return
				case <-time.After(d):
				}
			}
			cctx, cancel := context.WithTimeout(ctx, c.timeout)
			snap, err := fetchPrices(cctx, client, endpoint, c.priceModels)
			cancel()
			if err == nil {
				store.set(snap)
				log.Printf("prices: refreshed %d series from %s", len(snap.rows), c.prices)
				break
			}
			log.Printf("prices refresh: %v", err)
			if attempt >= len(pricesRetryLadder) {
				break // exhausted: fall back to the normal interval
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.pricesInterval):
		}
	}
	for {
		run()
		if ctx.Err() != nil {
			return
		}
	}
}

// renderPrices appends the price families; nil snapshot renders nothing.
func renderPrices(b *bytes.Buffer, snap *priceSnapshot) {
	if snap == nil {
		return
	}
	writeHeader(b, "omlx_price_usd_per_million_tokens", "gauge",
		"Provider list price in USD per million tokens per direction "+
			"(input|cache_read|cache_write|output). GAUGE: prices change; the payload's "+
			"per-request long-context overrides and extra fees are not modelled.")
	for _, r := range snap.rows {
		writeSample(b, "omlx_price_usd_per_million_tokens",
			`provider="`+escapeLabelValue(snap.provider)+
				`",model="`+escapeLabelValue(r.model)+
				`",direction="`+r.direction+`"`, r.value)
	}
	writeHeader(b, "omlx_price_last_refresh_timestamp_seconds", "gauge",
		"Unix seconds of the last successful price refresh; staleness is visible via time() - this.")
	writeSample(b, "omlx_price_last_refresh_timestamp_seconds",
		`provider="`+escapeLabelValue(snap.provider)+`"`,
		strconv.FormatInt(snap.at.Unix(), 10))
}
