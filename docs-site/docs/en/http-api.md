---
title: HTTP API
section: Reference
order: 10
description: Routes, request bodies, response fields and failure handling for v8.
---

# HTTP API

All routes below use `/v1` and `Authorization: Bearer <token>`.
The public readiness check is `GET /health`. Signed URLs carry their own
authorization. Use JSON for control bodies and raw bytes for content.

A path is relative to the configured directory. Use `.` for root reads.
Send either `path` or `pathBytes` (unpadded base64url of the original bytes).
Each component can contain up to 255 bytes. Absolute paths, parent traversal, NUL, `.filegate` and components starting with
`.fg-` are reserved. Use query parameters for reads, DELETE and content PUT.
For other mutations the table identifies the location.

| Method and route | Input | Success |
| --- | --- | --- |
| GET /system | No execution header | version, readOnly, execution, direct, tus, optional maintenanceError |
| GET /stat | path | Node |
| GET /entries | path and page options, or stream=true | Page or NDJSON |
| GET /search | path, q, page options | Page |
| GET /capacity | None | bytes, available |
| GET or HEAD /content | path, optional Range header | 200 or 206, attachment |
| PUT /content | path, optional overwrite=true, raw body | 201 Node |
| POST /directories | JSON path, optional ownership and acl | 201 Node |
| POST /move or /copy | JSON path and target path object, recursive for directory copies | Node |
| DELETE /entries | path, optional recursive=true | 204 |
| PATCH /ownership | path query, ownership object as body | Node |
| GET or PUT /acl | path and scope queries, ACL body on PUT | ACL |
| DELETE /acl | path and scope=default | 204 |
| POST /downloads/direct | JSON path and optional expiresIn | 201 signed GET |
| POST /uploads/direct | JSON path, size, optional write options | 201 signed PUT |
| POST /uploads | Same as direct upload, no overwrite | 201 id, uploadExpires and signed PATCH |
| GET /uploads/{id} | None | id, size, offset, expires |
| DELETE /uploads/{id} | None | 204 |
| POST /uploads/{id}/lease | JSON object, optional expiresIn | 201 signed PATCH |
| POST /uploads/{id}/commit | Empty JSON object | 201 Node |

Page options are `limit`, `offset`, `sort` (name, size, modified), `order`
(asc, desc) and `type` (file, directory, symlink, special). Defaults are
name ascending, all types and offset zero. See the [response shapes](/docs/en/browsing).

ACL scope is `access` or `default`. See [permissions](/docs/en/permissions)
for examples. Upload options include `expiresIn` in seconds, `ownership`,
`accessACL` and direct-only `overwrite`. Replacement keeps the destination
rights and excludes ownership and ACL overrides.

## Signed requests

Use the returned URL unchanged. It carries the method, target, identity,
options and expiration. No execution header or extra query is allowed.
Signed GET permits HEAD. Signed PATCH permits HEAD and supports
`X-HTTP-Method-Override`. OPTIONS advertises `Tus-Version: 1.0.0`,
`Tus-Extension: expiration` and `Tus-Max-Size` on a tus URL.
A CORS preflight from an allowed origin returns 204 without upload metadata.
The actual transfer always checks its signature and expiry. Send OPTIONS
without `Access-Control-Request-Method` for tus discovery.
See [transfer steps](/docs/en/uploads-downloads).

## Failures

Control errors contain `error` and `message`, with `completed` for partial
recursive operations. Search can return HTTP 200 with an `incomplete` page.
An `outcome_unknown` error means a mutation may already have taken effect.
Inspect the destination, source and permissions before deciding how to proceed.
A 503 with `execution_interrupted` means the worker stopped before the
operation could take effect. A 503 with `interrupted` can occur during shutdown.
For either code, check `completed` and reconcile partial operations before retrying.
Malformed request bodies return 400. HEAD has no body. A stream can fail after headers have
been sent. An invalid range returns 416.

| Status | Action |
| --- | --- |
| 400, 412, 415 | Check fields, tus version and media type |
| 401, 403 | Check credentials, signed link expiry, feature flags and Linux permissions |
| 404 | Recheck the path or upload ID and expiration |
| 408, 423, 503 | Check progress, respect Retry-After when present and recheck the offset |
| 409 | Check occupancy, mount boundaries or confirmed offset |
| 413 | Check configured limits or narrow the search |
| 500 | Inspect the service and reconcile any outcome_unknown before retrying |
| 501, 507 | Check filesystem ACL support, available space and quota |
