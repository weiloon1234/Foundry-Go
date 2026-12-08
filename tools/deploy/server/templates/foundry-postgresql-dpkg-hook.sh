#!/bin/sh
# Foundry-owned PostgreSQL dpkg hook
UNIT='@UNIT@'
STATE_DIR='@STATE_DIR@'
MARKER="$STATE_DIR/postgresql-was-active"
TIMEOUT='@TIMEOUT@'
KILL_AFTER='@KILL_AFTER@'
OWNER_UID='@OWNER_UID@'

command -v timeout >/dev/null 2>&1 || exit 0
command -v stat >/dev/null 2>&1 || exit 0

safe_dir() {
  [ ! -L "$STATE_DIR" ] && [ -d "$STATE_DIR" ] || return 1
  meta=$(stat -c '%u:%a' "$STATE_DIR" 2>/dev/null) || return 1
  [ "$meta" = "$OWNER_UID:700" ]
}

case "${1:-}" in
  pre)
    state=$(timeout -k "$KILL_AFTER" "$TIMEOUT" systemctl is-active "$UNIT" 2>/dev/null)
    rc=$?
    if [ "$rc" -eq 0 ] && [ "$state" = "active" ]; then
      if [ ! -e "$STATE_DIR" ] && [ ! -L "$STATE_DIR" ]; then
        umask 077
        mkdir -m 0700 "$STATE_DIR" 2>/dev/null || exit 0
      fi
      safe_dir || exit 0
      rm -f "$MARKER" 2>/dev/null || exit 0
      (umask 077; set -C; : >"$MARKER") 2>/dev/null || true
    else
      if safe_dir; then
        rm -f "$MARKER" 2>/dev/null || true
      fi
    fi
    ;;
  post)
    safe_dir || exit 0
    if [ -f "$MARKER" ] && [ ! -L "$MARKER" ]; then
      rm -f "$MARKER" 2>/dev/null || exit 0
      [ ! -e "$MARKER" ] && [ ! -L "$MARKER" ] || exit 0
      if timeout -k "$KILL_AFTER" "$TIMEOUT" systemctl is-enabled --quiet "$UNIT" >/dev/null 2>&1; then
        state=$(timeout -k "$KILL_AFTER" "$TIMEOUT" systemctl is-active "$UNIT" 2>/dev/null)
        if [ "$?" -eq 3 ] && [ "$state" = "inactive" ]; then
          timeout -k "$KILL_AFTER" "$TIMEOUT" systemctl start --no-block "$UNIT" >/dev/null 2>&1 || true
        fi
      fi
    fi
    ;;
esac
exit 0
