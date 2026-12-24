#!/bin/sh
set -eu

if command -v systemctl >/dev/null 2>&1; then
  if systemctl is-active --quiet filegate.service >/dev/null 2>&1; then
    cat >&2 <<'EOF'
filegate.service is currently running.

Stop the service before installing or upgrading Filegate:
  sudo systemctl stop filegate

On Debian, rejecting a v7 upgrade can cause dpkg to run the old v7
post-install script. Check the owner, group, mode and ACL of /srv/filegate/cloud
after this attempt. Restore the saved permissions before retrying.
Save permissions before running the package manager. Validate the new
configuration before starting Filegate.
EOF
    data=${FILEGATE_DATA_DIR:-/srv/filegate/cloud}
    if [ -d "$data" ] && [ ! -L "$data" ]; then
      stat -c 'Before rollback: uid=%u gid=%g mode=%a' -- "$data" >&2 || true
    fi
    exit 1
  fi
fi

if ! getent group filegate >/dev/null 2>&1; then
  groupadd --system filegate
fi

if ! id -u filegate >/dev/null 2>&1; then
  NOLOGIN="$(command -v nologin || true)"
  if [ -z "${NOLOGIN}" ]; then
    NOLOGIN="/usr/sbin/nologin"
  fi
  useradd \
    --system \
    --gid filegate \
    --home /nonexistent \
    --no-create-home \
    --shell "${NOLOGIN}" \
    --comment "Filegate service user" \
    filegate
fi

exit 0
