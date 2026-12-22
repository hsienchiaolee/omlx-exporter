package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidatePricesURL(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://openrouter.ai/api/v1/models", true},
		{"http://127.0.0.1:9/api/v1/models", true}, // loopback test hook
		{"http://localhost:9/api/v1/models", true},
		{"http://example.com/models", false},    // cleartext egress
		{"http://10.0.0.5/models", false},       // non-loopback http
		{"ftp://x.example/models", false},       // scheme
		{"https://u:p@x.example/models", false}, // userinfo
		{"https:///models", false},              // missing host
	} {
		_, err := validatePricesURL(tc.url)
		if tc.valid && err != nil {
			t.Errorf("%s: want valid, got %v", tc.url, err)
		}
		if !tc.valid && err == nil {
			t.Errorf("%s: want invalid, got nil", tc.url)
		}
	}
}

const pricesFixture = `{"data":[
 {"id":"a/opus","pricing":{"prompt":"0.000004","completion":"0.00002",
  "input_cache_read":"0.0000002","input_cache_write":"0.000005"}},
 {"id":"a/cheapest","pricing":{"prompt":"0","completion":"0"}},
 {"id":"a/router","pricing":{"prompt":"-1","completion":"-1"}},
 {"id":"a/not-listed","pricing":{"prompt":"0.000001","completion":"0.000002"}}]}`

func TestParseOpenRouterPrices(t *testing.T) {
	at := time.Unix(1700000000, 0)
	snap, err := parseOpenRouterPrices([]byte(pricesFixture), []string{
		"a/opus", "a/cheapest", "a/router", "a/missing"}, at)
	if err != nil {
		t.Fatal(err)
	}
	got := renderRows(snap)
	want := []string{
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/cheapest",direction="input"} 0`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/cheapest",direction="output"} 0`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="input"} 4`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="cache_read"} 0.2`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="cache_write"} 5`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="output"} 20`,
	}
	if len(got) != len(want) {
		t.Fatalf("rows=%d want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d:\n got %s\nwant %s", i, got[i], want[i])
		}
	}
	if _, err := parseOpenRouterPrices([]byte(`{"data":[]}`), []string{"a/x"}, at); err == nil {
		t.Error("allowlist matching nothing must fail the refresh (visible staleness)")
	}
	if _, err := parseOpenRouterPrices([]byte(`{not json`), []string{"a/x"}, at); err == nil {
		t.Error("malformed payload accepted")
	}
}

// renderRows renders samples only (for assertions).
func renderRows(snap *priceSnapshot) []string {
	var b strings.Builder
	for _, r := range snap.rows {
		b.WriteString(`omlx_price_usd_per_million_tokens{provider="` + snap.provider +
			`",model="` + r.model + `",direction="` + r.direction + `"} ` + r.value + "\n")
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

func TestRenderPrices(t *testing.T) {
	var b bytes.Buffer
	renderPrices(&b, nil)
	if b.Len() != 0 {
		t.Errorf("nil snapshot must render nothing, got %q", b.String())
	}
	snap, err := parseOpenRouterPrices([]byte(pricesFixture), []string{"a/opus"}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	renderPrices(&buf, snap)
	out := buf.String()
	for _, want := range []string{
		"# TYPE omlx_price_usd_per_million_tokens gauge",
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="cache_write"} 5`,
		"# TYPE omlx_price_last_refresh_timestamp_seconds gauge",
		`omlx_price_last_refresh_timestamp_seconds{provider="openrouter"} 1700000000`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRefreshPricesLoopFetchesAtStartup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, pricesFixture)
	}))
	defer srv.Close()
	t.Setenv(pricesURLEnv, srv.URL)

	c := config{timeout: 2 * time.Second, pricesInterval: time.Hour,
		priceModels: []string{"a/opus", "a/cheapest", "a/router"}}
	store := &priceStore{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { refreshPricesLoop(ctx, c, store); close(done) }()

	deadline := time.Now().Add(5 * time.Second)
	for store.snapshot() == nil {
		if time.Now().After(deadline) {
			t.Fatal("startup refresh never populated the store")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if snap := store.snapshot(); len(snap.rows) != 6 {
		t.Errorf("rows: got %d, want 6", len(snap.rows))
	}
}

func TestPricesEndpointDefault(t *testing.T) {
	t.Setenv(pricesURLEnv, "")
	ep, err := pricesEndpoint()
	if err != nil || ep != openRouterModelsURL {
		t.Errorf("got %q, %v; want the pinned OpenRouter URL", ep, err)
	}
}

func TestParsePriceModels(t *testing.T) {
	if got := parsePriceModels(" a/b , c/d ,, ", []string{"z"}); len(got) != 2 ||
		got[0] != "a/b" || got[1] != "c/d" {
		t.Errorf("flag wins and trims: got %q", got)
	}
	if got := parsePriceModels("", []string{" a/b "}); len(got) != 1 || got[0] != "a/b" {
		t.Errorf("file list trimmed: got %q", got)
	}
	if got := parsePriceModels("", nil); got != nil {
		t.Errorf("want nil, got %q", got)
	}
}

// Duplicate payload ids must collapse last-wins (render.go's dedup invariant:
// one duplicate label set makes strict scrapers reject the whole exposition),
// and non-finite price strings must never reach the exposition.
func TestParseOpenRouterPricesDedupAndNonFinite(t *testing.T) {
	payload := `{"data":[
	 {"id":"a/opus","pricing":{"prompt":"0.000001","completion":"NaN",
	  "input_cache_read":"1e400","input_cache_write":"-1"}},
	 {"id":"a/opus","pricing":{"prompt":"0.000004","completion":"0.00002"}}]}`
	snap, err := parseOpenRouterPrices([]byte(payload), []string{"a/opus"}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	got := renderRows(snap)
	want := []string{
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="input"} 4`,
		`omlx_price_usd_per_million_tokens{provider="openrouter",model="a/opus",direction="output"} 20`,
	}
	if len(got) != len(want) {
		t.Fatalf("rows=%d want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d:\n got %s\nwant %s", i, got[i], want[i])
		}
	}
}

func TestPricesNeverFollowRedirects(t *testing.T) {
	var targetHits int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		io.WriteString(w, pricesFixture)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusMovedPermanently)
	}))
	defer redirect.Close()

	// Same client shape refreshPricesLoop builds in production.
	client := &http.Client{
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if _, err := fetchPrices(context.Background(), client, redirect.URL, []string{"a/opus"}); err == nil {
		t.Error("301 must fail the refresh, not follow it")
	}
	if n := atomic.LoadInt32(&targetHits); n != 0 {
		t.Errorf("redirect target contacted %d times; redirects must never be followed", n)
	}
}

// A permanently unreachable (redirecting) endpoint keeps the store nil:
// no price series, not even the refresh timestamp.
func TestRefreshPricesLoopKeepsStoreNilOnRedirect(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://redirect-target.invalid/models", http.StatusMovedPermanently)
	}))
	defer redirect.Close()
	t.Setenv(pricesURLEnv, redirect.URL)

	c := config{timeout: 2 * time.Second, pricesInterval: time.Hour,
		priceModels: []string{"a/opus"}}
	store := &priceStore{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { refreshPricesLoop(ctx, c, store); close(done) }()
	time.Sleep(300 * time.Millisecond) // past the immediate first attempt
	cancel()
	<-done
	if store.snapshot() != nil {
		t.Error("store must stay nil: a redirecting fetch fails the refresh")
	}
}
