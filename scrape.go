package main

// Scraping: one bounded, concurrent fan-out over loopback to the oMLX admin
// API and main-API status endpoint; results keep a fixed order for
// deterministic rendering.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
)

type fetchResult struct {
	target string
	url    string
	body   []byte
	status int
	ok     bool // HTTP 200 + parseable JSON
	err    error
}

func (c config) endpoints() map[string]string {
	q := url.Values{"range": []string{c.window}}
	return map[string]string{
		targetUsageWindow:  c.base + "/admin/api/usage?" + q.Encode(),
		targetUsageToday:   c.base + "/admin/api/usage?range=today",
		targetStatsAlltime: c.base + "/admin/api/stats?scope=alltime",
		targetActivity:     c.base + "/admin/api/activity",
		targetStatus:       c.base + "/api/status",
	}
}

// maxBodyBytes caps an upstream response body.
const maxBodyBytes = 16 << 20

// httpClient builds the per-scrape client. Redirects are part of the loopback
// guarantee: a hop that fails validateLoopback is not followed, and the 3xx
// surfaces as an unavailable target.
func (c config) httpClient() *http.Client {
	return &http.Client{
		Timeout: c.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if _, err := validateLoopback(req.URL.String()); err != nil {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// fetch performs one admin API GET with the bearer key. Errors are for
// stderr logging; the key itself is never part of an error message.
func fetch(ctx context.Context, client *http.Client, key, label, endpoint string) fetchResult {
	res := fetchResult{target: label, url: endpoint}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		res.err = err
		return res
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		res.err = err
		return res
	}
	defer resp.Body.Close()
	res.status = resp.StatusCode
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		res.err = err
		return res
	}
	if len(body) > maxBodyBytes {
		res.err = fmt.Errorf("response from %s exceeds %d MiB", label, maxBodyBytes>>20)
		return res
	}
	res.body = body
	if resp.StatusCode != http.StatusOK {
		res.err = fmt.Errorf("HTTP %d from %s", resp.StatusCode, label)
		return res
	}
	if !json.Valid(body) {
		res.err = fmt.Errorf("response from %s is not valid JSON", label)
		return res
	}
	res.ok = true
	return res
}

// scrape fans out all five endpoints concurrently under one timeout and
// returns them in fixed order.
func scrape(ctx context.Context, c config, key string) []fetchResult {
	order := []string{targetUsageWindow, targetUsageToday, targetStatsAlltime, targetActivity, targetStatus}
	endpoints := c.endpoints()
	results := make([]fetchResult, len(order))
	client := c.httpClient()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, label := range order {
		wg.Add(1)
		go func(i int, label string) {
			defer wg.Done()
			results[i] = fetch(ctx, client, key, label, endpoints[label])
		}(i, label)
	}
	wg.Wait()
	return results
}
