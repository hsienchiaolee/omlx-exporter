# Shared install/launch helpers for scripts/deploy.sh and scripts/install.sh.
# Source AFTER setting: DRY_RUN BIN ENVFILE LABEL PLIST LOG DOMAIN.

KEYCHAIN_SERVICE="omlx-exporter" # matches main.go keychainService
GATE_MODE=file                   # file | keychain, set by secret_gate

fail() { echo "${PROG:-deploy}: $*" >&2; exit 1; }

run() { # print, then execute (dry-run prints only)
  echo "+ $*"
  if [[ $DRY_RUN -eq 0 ]]; then "$@"; fi
}

keychain_service() { # config file's keychainService wins, mirroring the exporter
  local f="${XDG_CONFIG_HOME:-$HOME/.config}/omlx-exporter/config.json" svc=""
  if [[ -f "$f" ]]; then
    svc=$(grep -o '"keychainService"[[:space:]]*:[[:space:]]*"[^"]*"' "$f" | head -1 | sed 's/.*"\([^"]*\)"$/\1/')
  fi
  printf '%s' "${svc:-$KEYCHAIN_SERVICE}"
}

keychain_lookup() { # succeeds iff a usable key exists in the Keychain
  # Mirrors the exporter: same binary path and account (with the same fallback).
  [[ -x /usr/bin/security ]] || return 1
  local acct key
  acct="${USER:-$(id -un)}"
  key=$(/usr/bin/security find-generic-password -s "$(keychain_service)" -a "$acct" -w 2>/dev/null) || return 1
  [[ -n "$key" ]]
}

secret_gate() { # accept $ENVFILE (mode 600, non-empty key) or a Keychain item
  if [[ -f "$ENVFILE" ]]; then
    local perms
    perms=$(stat -f '%Lp' "$ENVFILE")
    [[ "$perms" == "600" ]] || fail "$ENVFILE is mode $perms; it must be chmod 600. Run: chmod 600 $ENVFILE"
    grep -Eq '^(export[[:space:]]+)?OMLX_ADMIN_KEY=.+' "$ENVFILE" \
      || fail "$ENVFILE does not define a non-empty OMLX_ADMIN_KEY (the gate requires it; the exporter can also read the key from the macOS Keychain, but the install check requires one working source)"
    echo "secret gate: OK ($ENVFILE, mode 600, OMLX_ADMIN_KEY present)"
    return
  fi
  if keychain_lookup; then
    GATE_MODE=keychain
    KEYCHAIN_SERVICE=$(keychain_service)
    echo "secret gate: OK (Keychain item \"$KEYCHAIN_SERVICE\" for $(id -un))"
    return
  fi
  fail "$ENVFILE does not exist and no Keychain item \"$KEYCHAIN_SERVICE\" was found. Create one:
  Keychain (recommended): security add-generic-password -U -a \"\$USER\" -s $KEYCHAIN_SERVICE -w
  File: mkdir -p ~/.omlx && umask 077 && \
  printf 'OMLX_ADMIN_KEY=%q\n' '<main-api-key>' > $ENVFILE
The key never enters git and is never passed as a process arg."
}

write_plist() {
  run mkdir -p "$(dirname "$PLIST")" "$HOME/Library/Logs"
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "+ write $PLIST (KeepAlive; logs to $LOG; key from $([[ $GATE_MODE == keychain ]] && echo "Keychain item $KEYCHAIN_SERVICE" || echo "env file $ENVFILE"))"
  else
    local program
    if [[ "$GATE_MODE" == "keychain" ]]; then
      program="    <string>$BIN</string>"
    else
      program="    <string>/bin/zsh</string>
    <string>-c</string>
    <string>set -a; . \"$ENVFILE\"; set +a; exec \"$BIN\"</string>"
    fi
    cat > "$PLIST" <<PLIST_EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
$program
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
}

reload_agent() { # explicit gating so --dry-run touches nothing
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "+ launchctl bootout \"$DOMAIN/$LABEL\" (tolerated if not loaded)"
    echo "+ launchctl bootstrap \"$DOMAIN\" \"$PLIST\""
    echo "+ launchctl kickstart -k \"$DOMAIN/$LABEL\""
  else
    launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
    launchctl bootstrap "$DOMAIN" "$PLIST"
    launchctl kickstart -k "$DOMAIN/$LABEL"
  fi
}

verify_metrics() {
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "+ sleep 2; curl -s http://127.0.0.1:9101/metrics | head -n 20"
    echo "DRY RUN complete: nothing was changed."
    return
  fi
  sleep 2
  # Capture before printing: `curl | head` under pipefail fails with 141
  # (SIGPIPE) when the body exceeds 20 lines, which would mark a healthy
  # deploy as failed.
  local body
  if body=$(curl -fsS --max-time 5 http://127.0.0.1:9101/metrics); then
    printf '%s\n' "$body" | head -n 20 || true
    echo "== deployed: $LABEL${BUILD:+ (build $BUILD)}, scrape http://127.0.0.1:9101/metrics =="
  else
    echo "${PROG:-deploy}: 127.0.0.1:9101/metrics not answering; recent log lines:" >&2
    tail -n 30 "$LOG" >&2 || true
    exit 1
  fi
}
