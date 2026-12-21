#!/usr/bin/env bash
# Deploy omlx-exporter on the macOS host (from a clone of this repo):
# build -> ~/.local/bin/omlx-exporter, install the com.local-llm.omlx-exporter
# LaunchAgent, verify scrapeability on 127.0.0.1:9101.
#
#   ./scripts/deploy.sh            install
#   ./scripts/deploy.sh --dry-run  print what would be done, change nothing
#
# Requires: go on PATH, git (for the build stamp), and the main API key in
# the macOS Keychain (service "omlx-exporter") or in ~/.omlx/collector.env
# (chmod 600, containing OMLX_ADMIN_KEY). The key never enters git and never
# appears in process args.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="$HOME/.local/bin/omlx-exporter"
ENVFILE="$HOME/.omlx/collector.env"
LABEL="com.local-llm.omlx-exporter"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
LOG="$HOME/Library/Logs/omlx-exporter.log"
DOMAIN="gui/$(id -u)"

DRY_RUN=0
if [[ "${1:-}" == "--dry-run" ]]; then DRY_RUN=1; fi
if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  sed -n '2,12p' "$0"; exit 0
fi

# shellcheck source=common.sh
. "$(dirname "${BASH_SOURCE[0]}")/common.sh"

echo "== preflight =="
command -v go >/dev/null 2>&1 || fail "go is required on PATH (brew install go)"
echo "go: $(command -v go)"
secret_gate

cd "$REPO"
BUILD=$(git rev-parse --short HEAD 2>/dev/null) || fail "$REPO is not a git clone; deploy from a clone of this repo (the build stamp uses git rev-parse)"
[[ -z "$(git status --porcelain)" ]] || BUILD="$BUILD-dirty"
VER=$(git describe --tags --always --dirty 2>/dev/null) || VER="dev-$BUILD"
echo "build stamp: $BUILD (version $VER)"

echo "== build =="
run mkdir -p "$HOME/.local/bin"
run env GOOS=darwin GOARCH=arm64 go build -ldflags "-X main.build=$BUILD -X main.version=$VER" -o "$BIN" .
echo "binary: $BIN"

echo "== LaunchAgent =="
write_plist
reload_agent

echo "== verify =="
verify_metrics
