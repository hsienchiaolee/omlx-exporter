package main

// Config: the settings cascade (flags > config file > defaults), key
// resolution (env > macOS Keychain > key file), and input validation.
// Secrets are resolved here and live in none of the settings layers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

type config struct {
	listen  string
	base    string // validated loopback base URL of oMLX, no trailing slash
	window  string // validated usage range (e.g. "90d"); becomes the window label
	timeout time.Duration

	// Opt-in provider pricing (the only external egress; zero values = off).
	prices         string        // "" | "openrouter"
	priceModels    []string      // allowlisted provider slugs (exact id match)
	pricesInterval time.Duration // refresh interval when prices enabled
}

// Keychain integration (macOS): the exporter auto-detects a generic password
// with a service name for the current user, so installs need no env vars and
// no key file. The default name is defaultKeychainService; --keychain-service
// or the config file's keychainService overrides it. securityBinary is a var
// for tests. Where the security CLI is absent (e.g. Linux CI) the lookup is a
// no-op; where an unrelated binary occupies the path it fails safe to "".
const defaultKeychainService = "omlx-exporter"

var securityBinary = "/usr/bin/security"

// keychainKey returns the trimmed key from the macOS Keychain for the given
// service name, or "" when unavailable (no security CLI, item missing,
// keychain locked, timeout). Failure is non-fatal: resolution falls through
// to the file source.
func keychainKey(service string) string {
	if service == "" {
		return ""
	}
	if _, err := os.Stat(securityBinary); err != nil {
		return ""
	}
	acct := os.Getenv("USER")
	if acct == "" {
		if u, err := user.Current(); err == nil {
			acct = u.Username
		}
	}
	if acct == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The secret travels only on the stdout pipe: argv carries the service
	// name and account, never the key (asserted in TestResolveAdminKeyKeychain).
	out, err := exec.CommandContext(ctx, securityBinary,
		"find-generic-password", "-s", service, "-a", acct, "-w").Output()
	if err != nil {
		return "" // item missing, locked keychain, timeout; ExitError.Stderr discarded
	}
	return strings.TrimSpace(string(out))
}

// resolveAdminKey reads the main API key from OMLX_ADMIN_KEY, then the
// macOS Keychain (service as configured, current user), then the file named
// by OMLX_ADMIN_KEY_FILE. Whitespace is trimmed. The key value is never
// logged, only the source.
func resolveAdminKey(service string) (string, error) {
	if v := strings.TrimSpace(os.Getenv("OMLX_ADMIN_KEY")); v != "" {
		return v, nil
	}
	if k := keychainKey(service); k != "" {
		return k, nil
	}
	if f := strings.TrimSpace(os.Getenv("OMLX_ADMIN_KEY_FILE")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read OMLX_ADMIN_KEY_FILE %q: %w", f, err)
		}
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, nil
		}
		return "", fmt.Errorf("OMLX_ADMIN_KEY_FILE %q is empty", f)
	}
	return "", fmt.Errorf("no admin key: store it in the macOS Keychain "+
		"(security add-generic-password -U -a \"$USER\" -s %s -w), set OMLX_ADMIN_KEY (env), "+
		"or OMLX_ADMIN_KEY_FILE (path to a chmod-600 file); the key is never accepted as a process arg", service)
}

// fileConfig is the non-secret settings file at
// ~/.config/omlx-exporter/config.json (XDG_CONFIG_HOME is respected).
// Secrets must never live in it: it references keychain/file sources, it
// does not contain keys.
type fileConfig struct {
	KeychainService string   `json:"keychainService"`
	OMLX            string   `json:"omlx"`
	Listen          string   `json:"listen"`
	Window          string   `json:"window"`
	Timeout         string   `json:"timeout"` // Go duration, e.g. "10s"
	Prices          string   `json:"prices"`  // "" | "openrouter"
	PriceModels     []string `json:"priceModels"`
	PricesInterval  string   `json:"pricesInterval"` // Go duration, e.g. "24h"
}

// configPath is the settings file location; "" when undeterminable.
func configPath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "omlx-exporter", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "omlx-exporter", "config.json")
}

// loadFileConfig reads the settings file. A missing file is not an error.
func loadFileConfig() (fileConfig, error) {
	var fc fileConfig
	p := configPath()
	if p == "" {
		return fc, nil
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return fc, nil
	}
	if err != nil {
		return fc, fmt.Errorf("read config %s: %w", p, err)
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return fc, fmt.Errorf("parse config %s: %w", p, err)
	}
	return fc, nil
}

// pick returns the first non-empty value.
func pick(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// loopbackHosts are the only hostnames the exporter will poll with the main
// key attached.
var loopbackHosts = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}

// validateLoopback enforces that the polling target is loopback. It is also
// used as the redirect policy: every hop must pass it.
func validateLoopback(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse --omlx: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("--omlx must be an http(s) URL, got %q", raw)
	}
	if u.User != nil {
		// Userinfo would be echoed into fetch-error logs and is useless
		// against oMLX's bearer-auth API.
		return "", fmt.Errorf("--omlx URL must not contain userinfo")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return "", fmt.Errorf("--omlx target %q is not loopback: the main API key must only be sent over loopback", host)
		}
	} else if !loopbackHosts[host] {
		// Only the loopback names are accepted; arbitrary names resolving
		// (e.g. via /etc/hosts) to a loopback IP are not.
		return "", fmt.Errorf("--omlx target host %q is not a loopback name (127.0.0.1, localhost, ::1) or loopback IP", host)
	}
	return strings.TrimRight(raw, "/"), nil
}

// validateWindow keeps the range= query parameter to the documented grammar
// ("today" or digits + one of m/h/d/w), so the flag can never inject URL
// content.
func validateWindow(w string) error {
	const grammar = `--window must be "today" or <digits><unit m/h/d/w>, e.g. 90d`
	if w == "today" {
		return nil
	}
	if len(w) < 2 || strings.IndexByte("mhdw", w[len(w)-1]) < 0 {
		return fmt.Errorf("%s (got %q)", grammar, w)
	}
	for _, r := range w[:len(w)-1] {
		if r < '0' || r > '9' {
			return fmt.Errorf("%s (got %q)", grammar, w)
		}
	}
	return nil
}
