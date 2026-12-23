import { test, expect } from "bun:test";
import { Filegate, entryPath } from "../src/index";
import { resume, sourceOf } from "../src/browser";
import { createServer } from "node:http";
import { once } from "node:events";

test("credential scoping, raw responses and incomplete streams", async () => {
  const server = createServer((req, res) => {
    if (req.url?.startsWith("/v1/entries")) return res.end('{"entry":{"path":"first"}}\n');
    res.statusCode = 409;
    res.end(req.headers["x-filegate-execution"] ?? "service");
  }).listen(0, "127.0.0.1");
  try {
    await once(server, "listening");
    const addr = server.address();
    if (!addr || typeof addr === "string") throw Error("missing address");
    const c = new Filegate({ baseUrl: "http://127.0.0.1:" + addr.port, token: "fixture" });
    const actor = c.as({ uid: 42, gid: 13 });
    const response = await actor.contentRaw("example");
    expect(response.status).toBe(409);
    expect(await response.json()).toEqual({ uid: 42, gid: 13 });
    expect(await (await c.contentRaw("example")).text()).toBe("service");
    const stream = c.stream();
    expect((await stream.next()).value).toEqual({ path: "first" });
    await expect(stream.next()).rejects.toThrow("completion record");
  } finally {
    server.close();
  }
});
test("reject a different source before making a transfer request", async () => {
  const first = new File(["abc"], "one", { lastModified: 123 });
  const second = new File(["def"], "two", { lastModified: 123 });
  await expect(resume("unused", second, { source: sourceOf(first) })).rejects.toThrow("original");
});
test("invalid credential and origin rejected", () => {
  expect(() => new Filegate({ baseUrl: "https://bad.example/x", token: "t" })).toThrow();
  const c = new Filegate({ baseUrl: "https://good.example", token: "t" });
  expect(() => c.as({ uid: 0, gid: 1 })).toThrow();
  expect(
    entryPath({
      path: "�",
      pathBytes: "_w",
      directory: false,
      type: "file",
      uid: 1,
      gid: 1,
      mode: "0600",
      size: 0,
      modified: "2026-01-01T00:00:00Z",
    }),
  ).toEqual({ pathBytes: "_w" });
});
