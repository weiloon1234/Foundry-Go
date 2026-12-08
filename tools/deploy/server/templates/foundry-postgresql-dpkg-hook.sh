#!/bin/sh
# Foundry-owned PostgreSQL dpkg hook
UNIT='@UNIT@'
STATE_DIR='@STATE_DIR@'
MARKER="$STATE_DIR/postgresql-was-active"

case "${1:-}" in
  pre)
    if systemctl is-active --quiet "$UNIT" >/dev/null 2>&1; then
      umask 077
      [ ! -L "$STATE_DIR" ] || exit 0
      mkdir -p -m 0700 "$STATE_DIR" 2>/dev/null || exit 0
      [ -d "$STATE_DIR" ] && [ ! -L "$STATE_DIR" ] || exit 0
      [ ! -L "$MARKER" ] || exit 0
      : >"$MARKER" 2>/dev/null || true
    else
      rm -f "$MARKER" 2>/dev/null || true
    fi
    ;;
  post)
    if [ -f "$MARKER" ] && [ ! -L "$MARKER" ]; then
      rm -f "$MARKER" 2>/dev/null || true
      if systemctl is-enabled --quiet "$UNIT" >/dev/null 2>&1 \
         && ! systemctl is-active --quiet "$UNIT" >/dev/null 2>&1; then
        systemctl start --no-block "$UNIT" >/dev/null 2>&1 || true
      fi
    fi
    ;;
esac
exit 0
