#!/usr/bin/env bash
# Install/upgrade omlx-exporter from a GitHub release (no git clone, no Go):
# download the darwin binary for this Mac's arch, verify its SHA-256,
# install to ~/.local/bin, set up the LaunchAgent, verify scrapeability.
#
#   bash install.sh                   latest release
#   bash install.sh --version v0.1.0  pin a tag
#   bash install.sh --dry-run         print what would be done, change nothing
#
# The repo is private, so downloads need GitHub auth: the `gh` CLI on PATH,
# logged in (brew install gh && gh auth login). macOS only. Requires the main
# API key in the macOS Keychain (security add-generic-password -a "$USER"
# -s omlx-exporter -w) or in ~/.omlx/collector.env (chmod 600, containing
# OMLX_ADMIN_KEY). The key never appears in process args.
set -euo pipefail

PROG=install
OWNER_REPO="${OMLX_EXPORTER_REPO:-hsienchiaolee/omlx-exporter}"
BIN="$HOME/.local/bin/omlx-exporter"
ENVFILE="$HOME/.omlx/collector.env"
LABEL="com.local-llm.omlx-exporter"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
LOG="$HOME/Library/Logs/omlx-exporter.log"
DOMAIN="gui/$(id -u)"

DRY_RUN=0
TAG=""
# shellcheck source=common.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/common.sh" # provides fail()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) TAG="${2:?--version needs a tag, e.g. v0.1.0}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,14p' "$0"; exit 0 ;;
    *) fail "unknown argument: $1 (see --help)" ;;
  esac
done

TMP=$(mktemp -d "${TMPDIR:-/tmp}/omlx-install.XXXXXX")
trap 'rm -rf "$TMP"' EXIT

echo "== preflight =="
[[ "$(uname -s)" == "Darwin" ]] || fail "macOS only"
GOARCH=
case "$(uname -m)" in
  arm64)  GOARCH=arm64 ;;
  x86_64) GOARCH=amd64 ;;
  *) fail "unsupported architecture: $(uname -m)" ;;
esac
command -v gh >/dev/null 2>&1 || fail "gh is required (brew install gh && gh auth login)"
[[ -n "$(gh auth token 2>/dev/null)" ]] || fail "gh is not logged in; run: gh auth login"
command -v shasum >/dev/null 2>&1 || fail "shasum is required (ships with macOS)"
command -v tar   >/dev/null 2>&1 || fail "tar is required"
secret_gate

echo "== resolve release =="
if [[ -z "$TAG" ]]; then
  TAG=$(gh release view -R "$OWNER_REPO" --json tagName --jq .tagName)
  [[ -n "$TAG" ]] || fail "no published release found in $OWNER_REPO"
fi
ASSET="omlx-exporter_${TAG}_darwin_${GOARCH}.tar.gz"
echo "release: $TAG (darwin/$GOARCH from $OWNER_REPO)"

echo "== download + verify =="
( cd "$TMP" && gh release download "$TAG" -R "$OWNER_REPO" -p "$ASSET" -p "$ASSET.sha256" --clobber )
( cd "$TMP" && shasum -a 256 -c "$ASSET.sha256" )
tar xzf "$TMP/$ASSET" -C "$TMP"
[[ -f "$TMP/omlx-exporter" ]] || fail "archive did not contain the omlx-exporter binary"
echo "checksum: OK"

echo "== install =="
run mkdir -p "$HOME/.local/bin"
run cp "$TMP/omlx-exporter" "$BIN"
run chmod 755 "$BIN"
echo "binary: $BIN (build stamp: $TAG)"

echo "== LaunchAgent =="
write_plist
reload_agent

echo "== verify =="
verify_metrics
