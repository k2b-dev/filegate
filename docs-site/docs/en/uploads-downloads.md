---
title: Direct transfers and tus
section: Use
order: 20
description: Delegate one transfer and confirm when a resumable upload becomes visible.
---

# Direct transfers and tus

First authorize the operation in your backend. Configure `server.public_url`
and the exact browser origin in `server.allowed_origins`. Return only the
signed link and required transfer metadata to the browser. Use a cookie-free
origin and omit credentials.

## Stream one request

- Send `{"path":"report.pdf"}` to `POST /v1/downloads/direct`. The URL allows
  GET and HEAD with byte ranges. Treat the response as an attachment.
- Send `{"path":"new.pdf","size":1234}` to `POST /v1/uploads/direct`. PUT
  exactly 1234 bytes to the returned URL. A 201 response confirms publication.
  Authorize `overwrite` only when a replacement is intended.

The reply contains `url`, `method` and `expires`. Links can be reused until
expiration. Each new request needs a valid signature. Accepted streams can
continue past expiry. Resuming a download with Range can read a replacement
file. Verify the source in your application before joining ranges.

## Resume a large upload

Enable `tus.enabled` for sequential uploads of known size. Filegate implements
[tus 1.0](https://tus.io/protocols/resumable-upload) with expiration. There
is no public creation, concatenation, deferred length, checksum or termination.

1. Authorize the path and POST `{"path":"new.pdf","size":1234}` to
   `/v1/uploads`. Save the ID in the backend with the authorized user, source
   information and destination. The response includes `uploadExpires` and a
   shorter-lived signed URL. New files only.
2. On the signed URL send HEAD with `Tus-Resumable: 1.0.0`. Compare
   `Upload-Length` and `Upload-Offset` with the selected source. Confirm the
   original source explicitly after a new selection. Matching size, name and
   modification time alone cannot establish equal contents.
3. PATCH consecutive chunks with the same version, `Upload-Offset` and
   `Content-Type: application/offset+octet-stream`. A 204 confirms the new
   offset. Only confirmed progress extends `Upload-Expires`. On a lost reply
   or 409, use HEAD again. For a 401, reauthorize in the backend, POST `{}`
   to `/v1/uploads/{id}/lease` and probe the fresh URL. Keep the same ID.
4. When the confirmed offset equals the length, all bytes are private.
   A zero-length upload needs no PATCH. Recheck application permissions and
   POST `{}` to `/v1/uploads/{id}/commit`. Only a successful commit confirms
   that Filegate saved the file.

A name conflict or permission denial leaves the completed upload available
until expiration. Resolve the cause and authorize another attempt. If the
commit response is lost, the outcome can be **unknown**. A missing ID, a
matching length or an existing path cannot prove success. Reconcile against
independent evidence such as an application-held content digest and user
intent. Never automatically repeat publication, create a replacement upload
or remove the visible file in this case.

Canceling in the browser stops transmission. An authorized backend can
discard private bytes with DELETE on the ID. Otherwise the daemon removes
expired transfers. For examples see the [browser helper](/docs/en/ts-sdk)
and [Go client](/docs/en/go-sdk).

HEAD, status and lease renewal can observe the last confirmed offset during
a PATCH. A second authorized PATCH at the same offset can interrupt the first
body read. Use one sender per ID. An authorized DELETE also interrupts a body
read. Synchronization and publication remain exclusive. An interrupted chunk
may need complete retransmission. Bound chunk sizes accordingly.

A successful publication remains successful if private cleanup needs another
attempt. Check `maintenanceError` on the system endpoint. The daemon retries
cleanup during maintenance. A failed record sync must complete before a later
HEAD can confirm its new offset.
