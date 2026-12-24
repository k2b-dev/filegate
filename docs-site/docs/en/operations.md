---
title: Operate Filegate
section: Operate
order: 20
description: Check startup, deploy with systemd or containers, and diagnose failed transfers.
---

# Operate Filegate

Run `filegate validate` as the service user before starting `filegate serve`.
Both accept `--config`. Validation checks the configuration, paths, layout and
token. Startup also acquires exclusive staging access and checks private records.
`filegate version` reports the local build. `filegate status` calls the configured
listener with the backend token. `GET /health` only reports readiness.

## Run with systemd or Docker

The Linux packages create the `filegate` account and install a read-only
configuration. Provide the token separately, for example as a root-owned file
readable by group `filegate` with mode `0640`. The service stays disabled until
you enable it. Stop it before upgrading. The v8 installer preserves the owner and
permissions of existing data directories. A rejected Debian upgrade can
run the old v7 installer again. Follow the [migration precautions](/docs/en/upgrade)
before invoking the package manager.

The unit uses `ProtectSystem=strict` and allows writes under `/srv/filegate`.
Use one shared parent for data and staging in `ReadWritePaths=` so both
paths remain on the same mount. Check `ProtectHome`
before using home directories. Keep `TimeoutStopSec` longer than
`server.shutdown_timeout`. The unit uses `KillMode=mixed` to let the daemon
stop workers after their requests finish. Leave enough time for large transfers
and recursive operations. A forced stop can leave a partial result.
Use `systemctl enable --now filegate` after validation. Inspect startup failures
with `journalctl -u filegate`.

With `compose.example.yml`, mount one parent directory containing both data and
private staging. The image runs as UID 65532. Give it access to the config,
token and selected paths. Use `server.listen: 0.0.0.0:8080` inside the container.
Keep the published port private. The Caddy example forwards only direct requests.

Give the container more time to stop than `server.shutdown_timeout`. The Compose
example sets `stop_grace_period: 75s` for the default 60-second shutdown.
For a standalone container use `docker stop --timeout 75`. On Kubernetes set
`terminationGracePeriodSeconds: 75` or longer if a pre-stop hook also needs time.
The usual 10-second Docker and 30-second Kubernetes defaults can kill the
daemon before it flushes changes or reports partial results.

## Investigate failures

- A startup error about staging can mean a second daemon, a different mount,
  unsafe permissions, an unrelated layout or missing atomic rename support. Stop writers
  and back up the private directory before inspecting it. Restore matching
  settings and data together. Never pad a short file to the expected offset.
- Check `maintenanceError` in the authenticated status and service logs for
  cleanup failures. Filegate isolates damaged or mismatched upload records
  individually. It retains their private files for inspection and omits the
  IDs from active transfers. Check the log for the upload ID and reason.
  Isolated files still consume disk space outside the active reservation total.
  The warning remains until a clean restart.
  Check free space, ownership and mount health. Back up the staging directory
  before repairing it while stopped. Never move it to a different export.
- Disabling tus stops expiration processing and leaves pending transfers on disk.
  Re-enabling it checks their original tree and expiration.
- For a consistent backup, pause external writers too. Account for unfinished
  uploads and preserve Linux ownership, modes and ACLs.
