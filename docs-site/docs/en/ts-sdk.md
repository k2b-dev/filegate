---
title: TypeScript client
section: Integrate
order: 10
description: Use the backend client and a separate browser helper.
---

# TypeScript client

Install the client for Filegate v8.

```sh
npm install @k2b/filegate@8.0.0
```

Import the authenticated client only in your trusted backend. Use
`@k2b/filegate/browser` for transfers with signed links in the browser.

```ts
import { Filegate, entryPath } from "@k2b/filegate";

const files = new Filegate({ baseUrl: "http://127.0.0.1:8080", token });
for await (const node of files.stream(".")) {
  if (node.type === "file") await files.stat(entryPath(node));
}
const page = await files.list(".", { sort: "modified", order: "desc" });
const pending = await files.createUpload("reports/new.pdf", size);
```

Keep the ID in your authorized application context. Send the browser only
the link. The application supplies `renew` to return a fresh link for the same
ID after checking permissions.

```ts
import { resume, sourceOf } from "@k2b/filegate/browser";

const original = sourceOf(file);
await resume(url, file, {
  source: original,
  signal: controller.signal,
  renew,
  progress(sent, confirmed) {
    showProgress(sent, confirmed);
  },
});
```

Keep the original descriptor across file selection changes. Check the actual
source independently. For a Blob, only size is available. The helper requires
an explicit descriptor when HEAD reports previous progress. The browser uses
XHR for chunk progress. Configure `chunkSize` (8 MiB), `idleMs` (300000) and
`retryDelaysMs` ([1000, 2000, 5000]). Abort stops the local request.

After transfer, reauthorize in the backend and call `files.commit(pending.id)`.
For an ordinary upload, issue `files.directUpload(path, size)` and call
`putDirect(url, file)` from the browser module. See [transfer outcomes](/docs/en/uploads-downloads).

Use `files.as({ uid, gid, groups })` for a scoped client. `raw` and `contentRaw`
return HTTP responses including failures. Higher-level calls throw
`FilegateError` for HTTP errors. Configure `fetch` and `timeoutMs` in the
constructor. A request signal takes precedence over the optional timeout.

The configured timeout covers the whole request including its body. In Node,
`write` and `putDirect` accept a web `ReadableStream`. Check `page.incomplete`,
`reason` and `skipped` on search results.

The browser module exports `TransferError` with `status`, `retryable` and
`retryAfterMs`. Status zero indicates a transport failure. `FilegateError` also
exposes `retryAfterMs`. Forward the optional signal from `renew(signal)` to
your authorization request. Throw a typed HTTP error for a rejection.
The first 401 allows one renewal per confirmed offset even with an empty
retry budget. Each additional renewal costs a retry, including when a link
expires during backoff. A 401 on the first request with a replacement link
stops the helper.
A thrown progress callback rejects the transfer. Check the confirmed offset
before resuming because the server may have received the chunk. Temporary renewal
errors and network failures share the retry budget. Apply your own deadline to the
authorization request. The transfer idle timeout covers XHR only.
Cancellation stops the helper even if the renewal callback is still pending.
