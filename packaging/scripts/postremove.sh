#!/bin/sh
set -eu

BINDIR="${FILEGATE_BINDIR:-/usr/bin}"
ACTION="${1:-}"

case "$ACTION" in
  remove|purge|0)
    if [ -L "${BINDIR}/fg" ] && [ "$(readlink "${BINDIR}/fg")" = "filegate" ]; then
      rm -f "${BINDIR}/fg"
    fi
    ;;
esac

if command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi

exit 0
