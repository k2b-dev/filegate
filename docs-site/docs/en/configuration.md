---
title: Configure the daemon
section: Operate
order: 10
description: Choose read-only access or enable writes, direct links and resumable uploads.
---

# Configure the daemon

Pass one YAML document to `--config`. The default path is `/etc/filegate/conf.yaml`.
Unknown fields and legacy layouts fail validation. Restart to apply changes.

```yaml
root: /srv/filegate/cloud
read_only: true
auth:
  token_file: /etc/filegate/token
```

Use existing absolute paths. The service must be able to open the root and read
the token. Read-only mode is the default. It requires no working directory and
rejects `staging_dir` and enabled tus. Signed downloads can still be enabled.

## Enable writes

Mount the volume at `/srv/filegate`. Export only `cloud` over NFS. Create a
sibling `private` on the same mount, owned by the daemon and set to `0700`.
Keep it outside every public tree and backup browser. Separate bind mounts
can prevent atomic rename even on the same device. One daemon holds exclusive
access to this directory. Leave its contents to Filegate.

The complete example enables writes, direct links and tus. The numbers and
durations shown are defaults. Omit `public_url` to disable signed links and
omit `allowed_origins` to disable cross-origin browser access. Both URL fields
take exact HTTP or HTTPS origins without a path or trailing slash.

```yaml
root: /srv/filegate/cloud
read_only: false
staging_dir: /srv/filegate/private
auth:
  token_file: /etc/filegate/token
server:
  listen: 127.0.0.1:8080
  public_url: https://files.example.org
  allowed_origins: [https://app.example.org]
  header_timeout: 10s
  idle_timeout: 90s
  shutdown_timeout: 1m
  shutdown_cleanup: 0s
  header_bytes: 65536
execution: false
workers: 32
worker_timeout: 30s
limits:
  file_bytes: 10737418240
  copy_bytes: 53687091200
  json_bytes: 65536
  uploads: 16
  downloads: 64
  scans: 4
  streams: 4
  mutations: 2
  mutation_time: 1h
  stream_entries: 1000000
  takeover_timeout: 2s
  entries: 100000
  depth: 128
  page: 100
  max_page: 1000
  search_hits: 1000
  scan_time: 30s
  transfer_idle: 5m
  retry_after: 2
  lease: 1m
  max_lease: 5m
tus:
  enabled: true
  cleanup: 5m
  max_uploads: 100
  max_bytes: 107374182400
  lifetime: 24h
```

## Tune limits

- Durations use Go units such as `30s` or `5m`. Byte counts are integers.
  Capacity limits must be positive. The default listener accepts local connections only.
- `header_timeout` and `header_bytes` govern request headers. `idle_timeout`
  covers idle keep-alive connections. `transfer_idle` applies to stalled reads
  and writes. On SIGTERM or SIGINT the daemon stops accepting connections.
  `shutdown_timeout` sets the total time for active requests and cleanup.
  `shutdown_cleanup` reserves the last part of that time for cancellation,
  directory syncs and partial responses. Zero (the default) reserves 20%.
  An explicit duration must be positive and shorter than `shutdown_timeout`.
  At the total deadline the daemon closes remaining connections. Check the
  affected paths before retrying an operation with a missing response.
- `json_bytes` limits each control request. `file_bytes` limits each upload or
  copied file. `copy_bytes` limits total bytes across a copy.
- `uploads`, `downloads` and `scans` limit concurrent transfers and sorted listings.
  `streams` independently bounds live NDJSON enumerations.
  `retry_after` is the retry delay in seconds when capacity runs out.
  `workers` caps simultaneous Unix execution workers. Each worker request has a
  `worker_timeout` deadline. Enabling `execution`
  requires a privileged service. Allow enough workers for active PUTs plus
  simultaneous file operations. Downloads release their worker after opening the file. See [Permissions](/docs/en/permissions).
- `entries` and `depth` bound visits and recursion. `scan_time` bounds browsing
  and search on sorted pages. Streaming uses `stream_entries` and the
  progress deadline instead. `search_hits` limits matches before pagination. Keep `page` at
  or below `max_page`.
- `mutations` limits concurrent copies and recursive deletes. `mutation_time`
  is a cooperative deadline for each. A kernel operation can take longer.
- `takeover_timeout` bounds the wait for an interrupted PATCH to release its
  slot. A caller that receives 423 should probe the offset again.
- `lease` and `max_lease` set the default and maximum signed link lifetimes
  in whole seconds. A request can specify `expiresIn` in seconds.
- `tus.enabled` defaults to false. Enabling it requires writes and a public
  origin. `max_uploads` and `max_bytes` cap pending IDs and their combined
  declared sizes. These reservations do not allocate disk space. `lifetime`
  runs from creation or the last confirmed progress. `cleanup` sets the
  interval between expiration checks. Lower limits apply to new reservations.
  Existing uploads keep their reservations and can finish. A request larger
  than either byte limit receives 413. Temporary exhaustion returns 503 with
  `Retry-After`.
