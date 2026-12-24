import { request } from "node:http";
import { spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdtemp, mkdir, readFile, writeFile, stat, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import assert from "node:assert/strict";

export async function daemon(browserOrigin) {
  const base = await mkdtemp(join(tmpdir(), "fg-interop-"));
  const token = randomBytes(32).toString("hex");
  const listener = createServer().listen(0, "127.0.0.1");
  await once(listener, "listening");
  const addr = "127.0.0.1:" + listener.address().port;
  await new Promise((resolve) => listener.close(resolve));
  const origin = "http://" + addr;
  let child;

  async function start() {
    child = spawn(process.argv[2], ["serve", "--config", base + "/config"], { stdio: "inherit" });
    for (let i = 0; i < 200 && child.exitCode === null; i++) {
      if (
        await fetch(origin + "/health").then(
          (r) => r.ok,
          () => false,
        )
      )
        return;
      await delay(25);
    }
    throw Error("Filegate failed to start");
  }
  async function crashDuringPatch(id, url) {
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
  }
  async function shutdownDuringPut(stalled) {
    // Reconfigure only this disposable daemon. Wait for 100 Continue before
    // signalling, then wait for the listener to close before sending the rest.
    await stop();
    const config = JSON.parse(await readFile(base + "/config", "utf8"));
    config.server.shutdown_timeout = stalled ? "3s" : "10s";
    config.server.shutdown_cleanup = "2s";
    await writeFile(base + "/config", JSON.stringify(config));
    await start();
    const name = stalled ? "stalled" : "drained";
    const put = request(origin + "/v1/content?path=" + name, {
      method: "PUT",
      headers: { Authorization: "Bearer " + token, "Content-Length": "6", Expect: "100-continue" },
    });
    const ready = once(put, "continue");
    const result = once(put, "response");
    put.flushHeaders();
    await ready;
    put.write("abc");
    const stopped = stop();
    try {
      for (let i = 0; i < 200; i++) {
        const open = await fetch(origin + "/health", { headers: { Connection: "close" } })
          .then((r) => r.ok, () => false);
        if (!open) break;
        await delay(10);
      }
      if (!stalled) put.end("def");
      const [res] = await result;
      res.resume();
      assert.equal(res.statusCode, stalled ? 503 : 201);
      if (stalled) assert.ok(res.headers["retry-after"]);
    } finally {
      put.destroy();
      await stopped;
    }
    const path = base + "/tree/" + name;
    if (stalled) await assert.rejects(stat(path), { code: "ENOENT" });
    else assert.equal(await readFile(path, "utf8"), "abcdef");
  }
  async function stop(signal = "SIGTERM") {
    if (child && child.exitCode === null && !child.signalCode) {
      const exit = once(child, "exit");
      child.kill(signal);
      const [code, killed] = await exit;
      if (signal === "SIGKILL") assert.equal(killed, signal);
      else assert.equal(code, 0);
    }
  }
  try {
    for (const dir of ["tree", "work"]) await mkdir(base + "/" + dir, { mode: 0o700 });
    await writeFile(base + "/token", token, { mode: 0o600 });
    await writeFile(
      base + "/config",
      JSON.stringify({
        root: base + "/tree",
        staging_dir: base + "/work",
        read_only: false,
        auth: { token_file: base + "/token" },
        tus: { enabled: true },
        server: { listen: addr, public_url: origin, allowed_origins: [browserOrigin] },
      }),
    );
    await start();
    return {
      start,
      stop,
      crashDuringPatch,
      shutdownDuringPut,
      base,
      token,
      origin,
      async dispose() {
        try {
          await stop();
        } finally {
          await rm(base, { recursive: true, force: true });
        }
      },
    };
  } catch (err) {
    await stop();
    await rm(base, { recursive: true, force: true });
    throw err;
  }
}
