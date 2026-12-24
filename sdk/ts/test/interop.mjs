// Run with Node and a real Linux daemon. No Filegate SDK imports here.
import { Upload } from "tus-js-client";
import { daemon } from "./daemon.mjs";
import { writeFile, readFile, stat, unlink } from "node:fs/promises";
import assert from "node:assert/strict";

const { base, origin, token, crashDuringPatch, shutdownDuringPut, dispose } = await daemon("https://app.example");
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
  await crashDuringPatch(id, url);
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
  await shutdownDuringPut(false);
  await shutdownDuringPut(true);
  console.log("tus-js-client: restart, renewal, offsets, conflict and commit passed");
} finally {
  await dispose();
}
