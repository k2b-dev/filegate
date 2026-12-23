// Run with Node and a real Linux daemon. No Filegate SDK imports here.
import { request } from "node:http";
import { setTimeout as delay } from "node:timers/promises";
import { Upload } from "tus-js-client";
import { daemon } from "./daemon.mjs";
import { writeFile, readFile, stat, unlink } from "node:fs/promises";
import assert from "node:assert/strict";

const { base, origin, token, start, stop, dispose } = await daemon("https://app.example");
const target = base + "/tree/out";
const file = Buffer.from("1234567890");
async function backend(path, body, expected) {
  const r = await fetch(origin + "/v1/uploads" + path, {
    method: "POST",
    headers: { authorization: "Bearer " + token, "content-type": "application/json" },
    body: JSON.stringify(body),
  });
  if (expected) assert.equal(r.status, expected);
  else assert(r.ok, "backend returned " + r.status);
  return r.json();
}
function transfer(uploadUrl, interrupt) {
  return new Promise((resolve, reject) => {
    const offsets = [];
    const client = new Upload(file, {
      uploadUrl,
      storeFingerprintForResuming: false,
      chunkSize: 4,
      retryDelays: null,
      onBeforeRequest(req) {
        if (req.getMethod() === "PATCH") offsets.push(Number(req.getHeader("Upload-Offset")));
      },
      onChunkComplete() {
        if (interrupt) client.abort().then(() => resolve(offsets), reject);
      },
      onSuccess: () => resolve(offsets),
      onError: () => reject(Error("tus transfer failed")),
    });
    client.start();
  });
}

try {
  const { id, url } = await backend("", { path: "out", size: file.length });
  const options = await fetch(url, {
    method: "OPTIONS",
    headers: { origin: "https://app.example", "access-control-request-method": "PATCH" },
  });
  assert.equal(options.status, 204);
  assert.equal(options.headers.get("tus-version"), null);
  const discovery = await fetch(url, { method: "OPTIONS" });
  assert.equal(discovery.headers.get("tus-version"), "1.0.0");
  assert.equal(options.headers.get("access-control-allow-origin"), "https://app.example");
  assert.deepEqual(await transfer(url, true), [0]);
  // Kill the process only once unconfirmed bytes have reached the private inode.
  const item = base + "/work/filegate-v8/tus-" + id + "/data/item";
  const partial = request(url, {
    method: "PATCH",
    headers: {
      "Tus-Resumable": "1.0.0",
      "Upload-Offset": "4",
      "Content-Type": "application/offset+octet-stream",
      "Content-Length": "4",
    },
  });
  const closed = new Promise((resolve) => partial.once("close", resolve));
  partial.on("error", (e) => assert.equal(e.code, "ECONNRESET"));
  try {
    partial.write("XX");
    for (let i = 0; i < 200 && (await stat(item)).size < 6; i++) await delay(25);
    assert.equal((await stat(item)).size, 6);
    await stop("SIGKILL");
    await closed;
  } finally {
    partial.destroy();
  }
  await start();
  assert.equal((await stat(item)).size, 4);
  const renewed = await backend("/" + id + "/lease", {});
  assert.deepEqual(await transfer(renewed.url, false), [4, 8]);
  await assert.rejects(stat(target), { code: "ENOENT" });
  await writeFile(target, "other");
  await backend("/" + id + "/commit", {}, 409);
  assert.equal(await readFile(target, "utf8"), "other");
  await unlink(target);
  const node = await backend("/" + id + "/commit", {});
  assert.equal(node.mode, "0644");
  assert.deepEqual(await readFile(target), file);
  console.log("tus-js-client: restart, renewal, offsets, conflict and commit passed");
} finally {
  await dispose();
}
