# Shared install/launch helpers for scripts/deploy.sh and scripts/install.sh.
# Source AFTER setting: DRY_RUN BIN ENVFILE LABEL PLIST LOG DOMAIN.

fail() { echo "${PROG:-deploy}: $*" >&2; exit 1; }

run() { # print, then execute (dry-run prints only)
  echo "+ $*"
  if [[ $DRY_RUN -eq 0 ]]; then "$@"; fi
}

secret_gate() { # the operator creates $ENVFILE; refuse otherwise
  [[ -f "$ENVFILE" ]] || fail "$ENVFILE does not exist. Create it, e.g.:
  mkdir -p ~/.omlx && umask 077 && \
  printf 'OMLX_ADMIN_KEY=%q\n' '<main-api-key>' > $ENVFILE
The key never enters git and is never passed as a process arg."
  local perms
  perms=$(stat -f '%Lp' "$ENVFILE")
  [[ "$perms" == "600" ]] || fail "$ENVFILE is mode $perms; it must be chmod 600. Run: chmod 600 $ENVFILE"
  grep -Eq '^(export[[:space:]]+)?OMLX_ADMIN_KEY=.+' "$ENVFILE" \
    || fail "$ENVFILE does not define a non-empty OMLX_ADMIN_KEY (the gate requires it; the exporter can also read OMLX_ADMIN_KEY_FILE at runtime, but the install check requires the key to be present)"
  echo "secret gate: OK ($ENVFILE, mode 600, OMLX_ADMIN_KEY present)"
}

write_plist() {
  run mkdir -p "$(dirname "$PLIST")" "$HOME/Library/Logs"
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
    echo "deploy: 127.0.0.1:9101/metrics not answering; recent log lines:" >&2
    tail -n 30 "$LOG" >&2 || true
    exit 1
  fi
}
