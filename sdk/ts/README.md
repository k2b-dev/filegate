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
`putDirect(url, file)` from the browser module. See [transfer outcomes](https://filegate.dev/docs/en/uploads-downloads).

Use `files.as({ uid, gid, groups })` for a scoped client. `raw` and `contentRaw`
return HTTP responses including failures. Higher-level calls throw
`FilegateError` for HTTP errors. Configure `fetch` and `timeoutMs` in the
constructor. A request signal takes precedence over the optional timeout.
