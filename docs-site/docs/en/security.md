---
title: Secure the gateway
section: Operate
order: 30
description: Keep service credentials private and limit what a browser can do.
---

# Secure the gateway

The backend token grants full API access within the configured directory and
the daemon's Linux privileges. Authorize every path, identity, link renewal and
commit in your application. Keep the listener private. Use TLS outside loopback.

Generate a random token with at least 32 bytes of entropy, for example with
`openssl rand -hex 32`. Store one line in `auth.token_file` outside the data
and staging directories. Filegate trims surrounding whitespace and reads the
token at startup. The accepted length is 32 to 4096 bytes.

The same secret signs direct links using HMAC-SHA256 with a v8 context and a
binding to the configured path, device and inode. Change the token and restart
to invalidate all links, especially when reusing the same location for different
data. There is no individual revocation or single-use guarantee.

## Isolate browser transfers

Use a separate HTTPS origin without application cookies. Allow only known app
origins. CORS controls browser access, and anyone holding a valid link can use
it outside a browser. URLs contain readable signed parameters. Keep them out of
access logs, analytics, browser storage, error reports and referrers. Disable
proxy retries for mutations and request buffering. Preserve Range, OPTIONS,
HEAD, PATCH and tus headers. Match proxy timeouts and size limits to the daemon.

Responses use no-store, no-referrer, nosniff and a restrictive sandbox policy.
File contents are attachments. Render previews in your own isolated viewer.

## Trust the filesystem layout

Administrators control mounts, bind aliases, hard links and the ancestors of
the root and private directory. Keep secrets and private inodes out of the
export, including through alternate names. Filegate checks path components
through directory descriptors and never follows symlinks. A hard link inside
the tree still exposes its inode. External writers can rename or replace
entries during an operation. No Filegate lock coordinates those writers.

Prefer the local filesystem path on an NFS server. For a client mount, verify
cache visibility, UID mapping, root squashing, ACLs, rename and sync semantics
on that actual mount before enabling writes.
