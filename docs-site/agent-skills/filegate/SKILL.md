---
name: filegate
description: Integrate or operate the single-directory Filegate Linux gateway with the HTTP API, @k2b/filegate, the Go client, POSIX ACLs, signed links or resumable tus uploads.
---

# Filegate

Check the installed major first. These instructions describe the v8 development
contract. A v7 installation requires its matching documentation. The HTTP
prefix alone does not identify a compatible service.

## Connect a backend

- Keep the bearer token on a trusted backend. Authorize the requested path,
  operation and Unix identity there. Never accept a browser-supplied identity.
- Use `new Filegate({ baseUrl, token })` from `@k2b/filegate` or
  `filegate.New(origin, token, client)` from `github.com/k2b-dev/filegate/v8/sdk/filegate`.
  Methods act directly on one tree.
- Use relative paths and `.` for root reads. Preserve `pathBytes` when present
  with `entryPath(node)` in TypeScript or `node.RawPath()` in Go. Never use
  a lossy display label as an identifier.
- Use `GET /v1/entries` for sorted pages or `stream=true` for immediate NDJSON.
  Only a terminal done record confirms completeness. A new request sees the
  current tree. Recheck paths after external modifications. For search, check
  `incomplete`, `reason` and `skipped` before interpreting an empty page. A `changed` reason indicates concurrent
  changes below the search root.
- For directory provisioning, post `path` and `ownership` to `/v1/directories`.
  Pair uid and gid. Use `dirMode` such as `0700` or `2770` and `acl.default`
  for shared children. Specify `acl.access` separately. Confirm kernel values.
- Use no-replace by default. Overwrite requires explicit authorization. A
  recursive copy or delete can return a partial count. Inspect actual paths
  before attempting recovery. Raw SDK methods preserve error responses.
  Symlinks and special files stop recursive copies. Hidden reserved names
  stop both recursive copy and removal. Coordinate with other writers
  during deletion because a name can still change immediately before unlink.

## Give a browser limited access

Configure an HTTPS origin without application cookies and an explicit CORS
allowlist. Treat signed URLs as secrets. Never log, persist or share them.

1. For a direct transfer, POST to `/v1/downloads/direct` or `/v1/uploads/direct`.
   Uploads require an exact length. Use the issued URL unchanged.
2. With tus enabled, POST `path` and `size` to `/v1/uploads` once. Keep the ID
   in the authorized backend. Use `resume` from `@k2b/filegate/browser` or
   `filegate.Resume`. Check the original source before resuming.
3. On link expiry reauthorize, POST `{}` to `/v1/uploads/{id}/lease` and
   resume from HEAD. Use a single sender per ID. A replacement PATCH may
   interrupt a previous body read. Respect Retry-After and handle TransferError.
   The first renewal per offset is free. Further renewals, including
   after backoff, consume retries. Stop on immediate rejection. Do not start another upload automatically.
4. After the last confirmed byte, check permission again and POST `{}` to
   `/v1/uploads/{id}/commit`. Only a confirmed commit means saved. A missing
   ID or existing path after a lost response leaves the outcome uncertain.
   Reconcile independently before taking any further action.

## Operate one daemon

Start with `root`, `auth.token_file` and `read_only: true`. For writes, set
`read_only: false` and configure a separate service-owned `0700` staging
directory on the same mount outside the NFS export. Validate as the service
user. Run `filegate status` after starting. Keep the listener private.
Stop v7 and save directory ownership, modes and ACLs before upgrading.
On Debian, check them even after a rejected upgrade because dpkg may run the
old installer. Allow active work to drain before upgrades. The last part of `shutdown_timeout`
is reserved for cleanup. Check partial results before retrying after interruption.
Check `maintenanceError` for isolated uploads and pending cleanup.
Check local filesystem visibility separately from NFS client cache behavior.

See [HTTP](https://filegate.dev/docs/en/http-api),
[configuration](https://filegate.dev/docs/en/configuration) and
[migration](https://filegate.dev/docs/en/upgrade) for the corresponding
release. Never remove old metadata during a cutover.
