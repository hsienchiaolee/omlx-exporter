#!/usr/bin/env bash
# Deploy omlx-exporter ON the Mac Studio (from a clone of this repo):
# build -> ~/.local/bin/omlx-exporter, install the com.local-llm.omlx-exporter
# LaunchAgent, verify scrapeability on 127.0.0.1:9101.
#
#   ./scripts/deploy.sh            install
#   ./scripts/deploy.sh --dry-run  print what would be done, change nothing
#
# Requires: go on PATH, git (for the build stamp), and the operator-created
# secret file ~/.omlx/collector.env (chmod 600, containing OMLX_ADMIN_KEY).
# The key never enters git and never appears in process args.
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
  sed -n '2,11p' "$0"; exit 0
fi

run() { # print, then execute (dry-run prints only)
  echo "+ $*"
  if [[ $DRY_RUN -eq 0 ]]; then "$@"; fi
}

fail() { echo "deploy: $*" >&2; exit 1; }

echo "== preflight =="
command -v go >/dev/null 2>&1 || fail "go is required on PATH (brew install go)"
echo "go: $(command -v go)"

# Secret gate: the operator creates ~/.omlx/collector.env; refuse otherwise.
[[ -f "$ENVFILE" ]] || fail "$ENVFILE does not exist. Create it, e.g.:
  mkdir -p ~/.omlx && umask 077 && \
  printf 'OMLX_ADMIN_KEY=%q\n' '<main-api-key>' > $ENVFILE
The key never enters git and is never passed as a process arg."
PERMS=$(stat -f '%Lp' "$ENVFILE")
[[ "$PERMS" == "600" ]] || fail "$ENVFILE is mode $PERMS; it must be chmod 600. Run: chmod 600 $ENVFILE"
grep -Eq '^(export[[:space:]]+)?OMLX_ADMIN_KEY=.+' "$ENVFILE" \
  || fail "$ENVFILE does not define a non-empty OMLX_ADMIN_KEY (the gate requires it; the exporter can also read OMLX_ADMIN_KEY_FILE at runtime, but the install check requires the key to be present)"
echo "secret gate: OK ($ENVFILE, mode 600, OMLX_ADMIN_KEY present)"

cd "$REPO"
BUILD=$(git rev-parse --short HEAD 2>/dev/null) || fail "$REPO is not a git clone; deploy from a clone of this repo (the build stamp uses git rev-parse)"
[[ -z "$(git status --porcelain)" ]] || BUILD="$BUILD-dirty"
echo "build stamp: $BUILD"

echo "== build =="
run mkdir -p "$HOME/.local/bin"
run env GOOS=darwin GOARCH=arm64 go build -ldflags "-X main.build=$BUILD" -o "$BIN" .
echo "binary: $BIN"

echo "== LaunchAgent =="
run mkdir -p "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"
if [[ $DRY_RUN -eq 1 ]]; then
  echo "+ write $PLIST (KeepAlive; logs to $LOG; env loaded from $ENVFILE)"
else
  cat > "$PLIST" <<PLIST_EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/zsh</string>
    <string>-c</string>
    <string>set -a; . "$ENVFILE"; set +a; exec "$BIN"</string>
  </array>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>$LOG</string>
  <key>StandardErrorPath</key>
  <string>$LOG</string>
</dict>
</plist>
PLIST_EOF
  echo "wrote $PLIST"
fi

# Reload. Explicit gating so --dry-run touches nothing: bootout exits
# non-zero when the service isn't loaded yet (fine); bootstrap fails if the
# label is already loaded, hence bootout first.
if [[ $DRY_RUN -eq 1 ]]; then
  echo "+ launchctl bootout \"$DOMAIN/$LABEL\" (tolerated if not loaded)"
  echo "+ launchctl bootstrap \"$DOMAIN\" \"$PLIST\""
  echo "+ launchctl kickstart -k \"$DOMAIN/$LABEL\""
else
  launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
  launchctl bootstrap "$DOMAIN" "$PLIST"
  launchctl kickstart -k "$DOMAIN/$LABEL"
fi

echo "== verify =="
if [[ $DRY_RUN -eq 1 ]]; then
  echo "+ sleep 2; curl -s http://127.0.0.1:9101/metrics | head -n 20"
  echo "DRY RUN complete: nothing was changed."
  exit 0
fi
sleep 2
# Capture before printing: `curl | head` under pipefail fails with 141
# (SIGPIPE) when the body exceeds 20 lines, which would mark a healthy
# deploy as failed.
if body=$(curl -fsS --max-time 5 http://127.0.0.1:9101/metrics); then
  printf '%s\n' "$body" | head -n 20 || true
  echo "== deployed: $LABEL (build $BUILD), scrape http://127.0.0.1:9101/metrics =="
else
  echo "deploy: 127.0.0.1:9101/metrics not answering; recent log lines:" >&2
  tail -n 30 "$LOG" >&2 || true
  exit 1
fi
