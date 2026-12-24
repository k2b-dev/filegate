---
title: Development
section: Reference
order: 30
description: Locate the code that owns each guarantee and verify changes.
---

# Development

The daemon opens one configured tree. The filesystem is the only inventory.
A read-only service opens no staging area. A writable service pins a separate
private directory on the same mount and holds an exclusive descriptor lock.

| Layer | Responsibility |
| --- | --- |
| `cli` | Strict YAML, service credentials, listeners, cleanup and shutdown |
| `api/v1` and `adapter/http` | Wire types, validation, authentication, signed capabilities, CORS, deadlines and tus |
| `domain` | Paths, bounded enumeration, publication, ownership, ACLs and upload coordination |
| `infra/filesystem` | Descriptor-relative Linux operations, mount checks, POSIX ACLs and Unix workers |
| `sdk/filegate` and `sdk/ts` | Backend clients and independent resumable transfer helpers |

## Publication and recovery

The daemon prepares metadata on a private inode, synchronizes it and atomically
renames it. It then synchronizes the affected directories. The default uses
`RENAME_NOREPLACE`. A failure after rename can leave an uncertain outcome.
No database records success.

A pending upload has one data inode and an atomic metadata record. PATCH
synchronizes bytes before advancing the record. Recovery trims any unconfirmed
tail and rejects missing confirmed bytes. Commit publishes that same inode.
Per-ID coordination excludes concurrent cleanup, append and publication.
Unrelated requests do not wait for that upload's network or disk I/O.

## Verify the boundary

Start with focused Go tests. Run `make test-linux` for distinct UID and ACL
coverage in a disposable container. Use `make test-race` for concurrency.
Reproduce directory and sparse file measurements with
`go test -run '^$' -bench BenchmarkLive -benchmem -benchtime=10x ./integration`.
These numbers measure local filesystem work and allocations per operation.

After `make build`, run `npm ci` and `npm run build` in `sdk/ts`. From the
repository root run the independent protocol and browser checks.

```sh
node sdk/ts/test/interop.mjs ./bin/filegate
CHROME="$(command -v google-chrome)" node sdk/ts/test/browser.mjs ./bin/filegate
```

Both start disposable daemons. The official tus client is a test dependency.
Build Fibel with `make docs` after installing its locked dependencies.
