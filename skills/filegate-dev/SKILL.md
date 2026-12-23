---
name: filegate-dev
description: Develop, test or review Filegate itself, including its Linux daemon, HTTP API, Go and TypeScript clients, Fibel docs and portable integration skill.
---

# Filegate development

Read the current public types, owning implementation, focused tests and docs.
The v8 contract serves one static directory. The filesystem is the only
inventory. Keep it independent of external writers. No database, file IDs,
history, watcher, storage providers or compatibility routes.

- `domain` owns bounded tree operations, publication, ownership and ACL rules,
  per-upload coordination and recovery. No imports from adapters or infra.
- `infra/filesystem` pins Linux descriptors, checks mounts, applies POSIX ACLs
  and runs workers with selected Unix credentials.
- `api/v1` defines the wire contract. `adapter/http` handles validation,
  bearer authentication, signed capabilities, CORS, deadlines and tus.
- `cli` owns strict YAML, listeners, lifecycle and status.
- Update `sdk/filegate`, `sdk/ts`, Fibel and the portable skill together.
  Preserve non-success HTTP responses in raw methods.

## Invariants

Reject path escapes, reserved components and symlink traversal. Preserve raw
name bytes across HTTP, signing, restart and Unix execution. Check pinned
descriptors before using content. A read-only root never opens staging.

Prepare final rights, including destination inheritance, before publication.
Sync the file and use same-mount atomic rename with no-replace by default.
Sync affected directories. Never change a public inode to recover a failed
private operation. Report uncertain outcomes after a lost publication result.
Only an authorized backend supplies execution credentials. Keep worker
permission checks separate from privileged provisioning. Never retry a denied
operation with service privileges.

Bind direct grants to the tree, operation, path or upload ID, identity, options,
length where applicable and expiry. Never expose a signed URL in diagnostics.
Check admission on each request. Preserve progress deadlines and bounded slots.

Serialize work per upload ID. Never hold a shared mutex across disk or network
I/O. Sync bytes before advancing the atomic record. Trim unconfirmed tails on
restart and fail on missing confirmed data. Publish the same inode only after
an explicit commit. Keep expired cleanup inside the private service area.
Do not infer success from a missing ID. The official tus client is test-only.


## Verification

Locally, run focused `go test -run` for the touched packages. The CI `gate`
runs `make test-linux` for the actual Linux filesystem and HTTP integration
seam, the race suite, the SDK tests and `make docs`; run them locally only as
`AGENTS.md` allows on shared machines. Test durability
with injected failures and concurrency with channels, not arbitrary sleeps.
Keep `skills/filegate` and `docs-site/agent-skills/filegate` identical.
Use independent reviews for substantial persistence or security changes.
