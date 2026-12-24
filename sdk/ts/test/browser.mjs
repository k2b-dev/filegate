// Browser receives only scoped links. Backend calls stay in this Node process.
import { randomBytes } from "node:crypto";
import { chromium } from "playwright-core";
import { createServer } from "node:http";
import { once } from "node:events";
import { readFile, writeFile } from "node:fs/promises";
import assert from "node:assert/strict";
import { Filegate, entryPath } from "../dist/index.js";
import { putDirect } from "../dist/browser.js";
import { daemon } from "./daemon.mjs";

const site = createServer(async (req, res) => {
  if (["/browser.js", "/utils.js"].includes(req.url)) {
    res.setHeader("Content-Type", "text/javascript");
    res.end(await readFile(new URL("../dist" + req.url, import.meta.url)));
  } else res.end("<!doctype html><title>Filegate client test</title>");
}).listen(0, "127.0.0.1");
await once(site, "listening");
let browser, service;
try {
  const origin = "http://127.0.0.1:" + site.address().port;
  service = await daemon(origin);
  const files = new Filegate({ baseUrl: service.origin, token: service.token });
  const stream = () => new Blob(["stream"]).stream();
  await files.write("backend-stream", stream());
  const streamLink = await files.directUpload("direct-stream", 6);
  await putDirect(streamLink.url, stream());
  for (const name of ["backend-stream", "direct-stream"]) {
    assert.equal(await (await files.read(name)).text(), "stream");
  }
  browser = await chromium.launch({ executablePath: process.env.CHROME });
  const page = await browser.newPage();
  await page.goto(origin);
  const headers = [];
  page.on("request", (r) => {
    if (r.url().startsWith(service.origin)) headers.push(r.headers());
  });
  await files.mkdir("shared", { ownership: { dirMode: "2770" } });
  const direct = await files.directUpload("shared/direct", 6);
  await page.evaluate(async (url) => {
    const { putDirect } = await import("/browser.js");
    await putDirect(url, "abcdef");
  }, direct.url);
  const link = await files.directDownload("shared/direct");
  assert.deepEqual(
    await page.evaluate(async (url) => {
      const head = await fetch(url, { method: "HEAD", credentials: "omit" });
      const r = await fetch(url, { headers: { Range: "bytes=1-3" }, credentials: "omit" });
      return [head.headers.get("content-length"), r.status, await r.text()];
    }, link.url),
    ["6", 206, "bcd"],
  );

  // A renewed URL can work for HEAD, then expire during another stalled PATCH.
  let patches = 0;
  await page.route(origin + "/retry/*", async (route) => {
    const req = route.request();
    if (!req.url().endsWith("/" + patches)) return route.fulfill({ status: 401 });
    const headers = { "Tus-Resumable": "1.0.0", "Upload-Length": "1" };
    if (req.method() === "HEAD")
      return route.fulfill({ status: 200, headers: { ...headers, "Upload-Offset": "0" } });
    if (++patches < 3) return route.fulfill({ status: 408 });
    return route.fulfill({ status: 204, headers: { ...headers, "Upload-Offset": "1" } });
  });
  assert.equal(await page.evaluate(async () => {
    const { resume } = await import("/browser.js");
    let renewals = 0;
    await resume("/retry/0", new Blob(["x"]), {
      retryDelaysMs: [0, 0, 0],
      renew: async () => "/retry/" + ++renewals,
    });
    return renewals;
  }), 2);
  assert.equal(patches, 3);

  for (const temporary of [503, 0]) {
    const statuses = [200, 401, temporary, 401, 200, 204];
    const url = origin + "/backoff/" + temporary;
    await page.route(url, (route) => {
      const status = statuses.shift();
      if (status === 0) return route.abort("failed");
      return route.fulfill({
        status,
        headers: {
          "Tus-Resumable": "1.0.0",
          "Upload-Length": "1",
          "Upload-Offset": status === 204 ? "1" : "0",
        },
      });
    });
    const renewals = await page.evaluate(async (url) => {
      const { resume } = await import("/browser.js");
      let count = 0;
      await resume(url, new Blob(["x"]), {
        retryDelaysMs: [0, 0, 0],
        renew: async () => {
          count++;
          return url;
        },
      });
      return count;
    }, url);
    assert.equal(renewals, 2);
    assert.equal(statuses.length, 0);
  }

  const callbackUpload = await files.createUpload("callback", 1024);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.evaluate(async (url) => {
    const { resume } = await import("/browser.js");
    const failure = Error("progress callback");
    try {
      await resume(url, new Blob([new Uint8Array(1024)]), {
        progress(sent, confirmed) {
          if (sent > confirmed) throw failure;
        },
      });
      throw Error("missing rejection");
    } catch (e) {
      if (e !== failure) throw e;
    }
  }, callbackUpload.url);
  assert.deepEqual(errors, []);

  const upload = await files.createUpload("shared/big", 10);
  const run = (url, interrupt) =>
    page.evaluate(
      async ({ url, interrupt }) => {
        const { resume, sourceOf } = await import("/browser.js");
        const file = new File(["1234567890"], "large", { lastModified: 123 });
        const controller = new AbortController();
        const progress = [];
        try {
          await resume(url, file, {
            source: sourceOf(file),
            chunkSize: 4,
            renew: interrupt ? undefined : () => window.renewLink(),
            signal: controller.signal,
            progress(sent, confirmed) {
              progress.push([sent, confirmed]);
              if (interrupt && confirmed === 4) controller.abort();
            },
          });
        } catch (err) {
          if (!controller.signal.aborted) throw err;
        }
        return progress;
      },
      { url, interrupt },
    );
  const before = await run(upload.url, true);
  assert(before.some(([sent, confirmed]) => sent > confirmed));
  assert.equal((await files.upload(upload.id)).offset, 4);
  await service.crashDuringPatch(upload.id, upload.url);
  const lease = await files.renew(upload.id, { expiresIn: 1 });
  await new Promise((resolve) => setTimeout(resolve, Math.max(0, Date.parse(lease.expires) - Date.now() + 1)));
  let renewals = 0;
  await page.exposeFunction("renewLink", async () => {
    renewals++;
    return (await files.renew(upload.id)).url;
  });
  const after = await run(lease.url, false);
  assert.equal(renewals, 1);
  assert.deepEqual(after[0], [4, 4]);
  assert.deepEqual(after.at(-1), [10, 10]);
  assert.equal((await files.contentRaw("shared/big")).status, 404);
  const node = await files.commit(upload.id);
  assert.equal(node.mode, "0644");
  assert.equal(await (await files.read("shared/big")).text(), "1234567890");
  assert(headers.length > 0 && headers.every((h) => !h.authorization && !h.cookie));
  await writeFile(Buffer.concat([Buffer.from(service.base + "/tree/shared/"), Buffer.from([255])]), "raw");
  const nodes = await Array.fromAsync(files.stream("shared"));
  const raw = nodes.find((n) => n.pathBytes);
  assert(raw);
  assert.equal(await (await files.read(entryPath(raw))).text(), "raw");
  await files.copy(entryPath(raw), "copy");
  await files.move("copy", "moved");
  assert.equal((await files.search(".", "move")).items.length, 1);
  await files.remove("shared", true);
  const rotated = await files.createUpload("rotated", 3);
  await service.stop();
  const nextToken = randomBytes(32).toString("hex");
  await writeFile(service.base + "/token", nextToken);
  await service.start();
  assert.equal(
    await page.evaluate(async (url) => (await fetch(url, { credentials: "omit" })).status, link.url),
    401,
  );
  const next = new Filegate({ baseUrl: service.origin, token: nextToken });
  const renewed = await next.renew(rotated.id);
  await page.evaluate(async ({ old, fresh }) => {
    const { resume, FilegateError } = await import("/browser.js");
    const abort = new AbortController();
    try {
      await resume(old, new Blob(["abc"]), {
        signal: abort.signal,
        renew: (signal) => {
          if (signal !== abort.signal) throw Error("missing signal");
          abort.abort("cancel");
          return new Promise(() => {});
        },
      });
      throw Error("missing cancellation");
    } catch (e) {
      if (e !== "cancel") throw e;
    }
    let attempts = 0;
    await resume(old, new Blob(["abc"]), {
      retryDelaysMs: [0, 0],
      renew: async () => {
        if (++attempts === 1) throw new FilegateError(423, { error: "busy", message: "busy" });
        return fresh;
      },
    });
    if (attempts !== 2) throw Error("unexpected renewal count");
  }, { old: rotated.url, fresh: renewed.url });
  // Exhaust network retries before the first 401. The renewed link points
  // at the same completed private upload, so no additional PATCH is needed.
  for (const failures of [0, 3]) {
    let remaining = failures;
    await page.route(rotated.url, (route) =>
      remaining-- > 0 ? route.abort("failed") : route.continue(),
    );
    await page.evaluate(async ({ old, fresh, failures }) => {
      const { resume, sourceOf, TransferError } = await import("/browser.js");
      const file = new Blob(["abc"]);
      for (const denied of [false, true]) {
        let renewals = 0;
        try {
          await resume(old, file, {
            source: sourceOf(file),
            retryDelaysMs: Array(failures).fill(0),
            renew: async () => {
              if (++renewals > 1) throw Error("unbounded renewal");
              return denied ? old : fresh;
            },
          });
          if (denied) throw Error("accepted invalid link");
        } catch (e) {
          if (!denied || !(e instanceof TransferError) || e.status !== 401) throw e;
        }
        if (renewals !== 1) throw Error("missing renewal");
      }
    }, { old: rotated.url, fresh: renewed.url, failures });
    await page.unroute(rotated.url);
  }
  await next.commit(rotated.id);
  assert.equal(await (await next.read("rotated")).text(), "abc");
  console.log(
    "Chromium: PUT, HEAD, Range, tus progress, cancel, restart, resume, commit and TS backend passed",
  );
} finally {
  try {
    await browser?.close();
  } finally {
    site.close();
    await service?.dispose();
  }
}
