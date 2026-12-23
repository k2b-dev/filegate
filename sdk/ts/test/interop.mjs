// Run with Node and a real Linux daemon. No Filegate SDK imports here.
import { Upload } from "tus-js-client"
import { spawn } from "node:child_process"
import { randomBytes } from "node:crypto"
import { once } from "node:events"
import { mkdtemp, mkdir, writeFile, rm, readFile, stat, unlink } from "node:fs/promises"
import { createServer } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import assert from "node:assert/strict"

const base = await mkdtemp(join(tmpdir(), "fg-interop-"))
const token = randomBytes(32).toString("hex")
const listener = createServer().listen(0, "127.0.0.1")
await once(listener, "listening")
const addr = "127.0.0.1:" + listener.address().port
await new Promise(resolve => listener.close(resolve))
const origin = "http://" + addr
const target = base + "/tree/out"
const file = Buffer.from("1234567890")
let child

async function start() {
  child = spawn(process.argv[2], ["serve", "--config", base + "/config"], {stdio:"inherit"})
  for (let i = 0; i < 200 && child.exitCode === null; i++) {
    if (await fetch(origin + "/health").then(r => r.ok, () => false)) return
    await delay(25)
  }
  throw Error("Filegate failed to start")
}
async function stop() {
  if (child && child.exitCode === null && !child.signalCode) {
    const exit = once(child, "exit")
    child.kill("SIGTERM")
    assert.equal((await exit)[0], 0)
  }
}
async function backend(path, body, expected) {
  const r = await fetch(origin + "/v1/uploads" + path, { method: "POST",
    headers: {authorization: "Bearer " + token, "content-type":"application/json"},
    body: JSON.stringify(body) })
  if (expected) assert.equal(r.status, expected)
  else assert(r.ok, "backend returned " + r.status)
  return r.json()
}
function transfer(uploadUrl, interrupt) {
  return new Promise((resolve, reject) => {
    const offsets = []
    const client = new Upload(file, { uploadUrl, storeFingerprintForResuming:false,
      chunkSize:4, retryDelays:null,
      onBeforeRequest(req) {
        if (req.getMethod() === "PATCH") offsets.push(Number(req.getHeader("Upload-Offset")))
      },
      onChunkComplete() {
        if (interrupt) client.abort().then(() => resolve(offsets), reject)
      },
      onSuccess: () => resolve(offsets),
      onError: () => reject(Error("tus transfer failed")) })
    client.start()
  })
}

try {
  for (const dir of ["tree","work"]) await mkdir(base + "/" + dir, { mode:0o700 })
  await writeFile(base + "/token", token, {mode:0o600})
  await writeFile(base + "/config", JSON.stringify({ root:base + "/tree", staging_dir:base + "/work",
    read_only:false, auth:{token_file:base + "/token"}, tus:{enabled:true},
    server:{listen:addr, public_url:origin, allowed_origins:["https://app.example"]} }))
  await start()
  const {id, url} = await backend("", {path:"out", size:file.length})
  const options = await fetch(url, {method:"OPTIONS",headers:{origin:"https://app.example","access-control-request-method":"PATCH"}})
  assert.equal(options.headers.get("tus-version"),"1.0.0")
  assert.equal(options.headers.get("access-control-allow-origin"),"https://app.example")
  assert.deepEqual(await transfer(url,true),[0])
  await stop()
  await start()
  const renewed = await backend("/" + id + "/lease", {})
  assert.deepEqual(await transfer(renewed.url,false),[4,8])
  await assert.rejects(stat(target), {code:"ENOENT"})
  await writeFile(target, "other")
  await backend("/" + id + "/commit", {}, 409)
  assert.equal(await readFile(target,"utf8"), "other")
  await unlink(target)
  await backend("/" + id + "/commit", {})
  assert.deepEqual(await readFile(target), file)
  console.log("tus-js-client: restart, renewal, offsets, conflict and commit passed")
} finally {
  await stop()
  await rm(base, {recursive:true, force:true})
}
