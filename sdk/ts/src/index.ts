import type {
  ACL,
  ACLScope,
  Created,
  DirectoryOptions,
  DirectURL,
  ExecutionIdentity,
  LeaseOptions,
  ListingOptions,
  Node,
  Ownership,
  Page,
  Path,
  StreamEntry,
  System,
  Upload,
  WriteOptions,
} from "./types.js";
import { checked, FilegateError, streamOptions } from "./utils.js";
export type * from "./types.js";
export { FilegateError } from "./utils.js";

export interface Config {
  baseUrl: string;
  token: string;
  fetch?: typeof fetch;
  timeoutMs?: number;
}
const name = (p: Path) => (typeof p === "string" ? { path: p } : { pathBytes: p.pathBytes });
export const entryPath = (n: Node): Path => (n.pathBytes ? { pathBytes: n.pathBytes } : n.path);
const uploadPath = (id: string) => {
  if (!/^[a-zA-Z0-9_-]+$/.test(id)) throw new TypeError("Invalid upload ID");
  return "uploads/" + id;
};
type Query = Record<string, string | number | boolean | undefined>;

export class Filegate {
  private readonly origin: string;
  private readonly request: typeof fetch;
  private execution?: string;

  constructor(private readonly config: Config) {
    const url = new URL(config.baseUrl);
    if (
      !/^https?:$/.test(url.protocol) ||
      url.username ||
      url.password ||
      url.search ||
      url.hash ||
      url.pathname !== "/" ||
      !config.token
    )
      throw new TypeError("Filegate requires an HTTP origin and a token");
    this.origin = url.origin;
    this.request = (config.fetch ?? globalThis.fetch).bind(globalThis);
  }

  as(identity: ExecutionIdentity): Filegate {
    const valid = (n: number) => Number.isInteger(n) && n >= 0 && n < 0xffffffff;
    if (
      !valid(identity.uid) ||
      !identity.uid ||
      !valid(identity.gid) ||
      (identity.groups?.length ?? 0) > 64 ||
      identity.groups?.some((id) => !valid(id))
    )
      throw new TypeError("Invalid execution identity");
    const scoped = new Filegate(this.config);
    scoped.execution = JSON.stringify(identity);
    return scoped;
  }

  /** Preserve non-success HTTP responses for application-specific handling. */
  raw(method: string, route: string, query: Query = {}, init: RequestInit = {}): Promise<Response> {
    const url = new URL(this.origin + "/v1/" + route);
    for (const [k, v] of Object.entries(query)) if (v !== undefined) url.searchParams.set(k, String(v));
    const headers = new Headers(init.headers);
    headers.set("Authorization", "Bearer " + this.config.token);
    headers.delete("X-Filegate-Execution");
    if (this.execution) headers.set("X-Filegate-Execution", this.execution);
    const timeout = this.config.timeoutMs;
    const signal = init.signal ?? (timeout === undefined ? undefined : AbortSignal.timeout(timeout));
    return this.request(url, { ...init, ...streamOptions(init.body), method, headers, signal, redirect: "error", credentials: "omit" });
  }

  private async json<T>(method: string, route: string, query?: Query, data?: unknown): Promise<T> {
    const res = await this.raw(
      method,
      route,
      query,
      data === undefined
        ? {}
        : {
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(data),
          },
    );
    return checked(res).then((r) => r.json());
  }

  system(): Promise<System> {
    return this.json("GET", "system");
  }
  capacity(): Promise<{ bytes: number; available: number }> {
    return this.json("GET", "capacity");
  }
  stat(path: Path): Promise<Node> {
    return this.json("GET", "stat", name(path));
  }
  list(path: Path = ".", options: ListingOptions = {}): Promise<Page> {
    return this.json("GET", "entries", { ...options, ...name(path) });
  }
  search(path: Path, q: string, options: ListingOptions = {}): Promise<Page> {
    return this.json("GET", "search", { ...options, ...name(path), q });
  }
  async *stream(path: Path = ".", signal?: AbortSignal): AsyncGenerator<Node> {
    const res = await checked(await this.raw("GET", "entries", { ...name(path), stream: true }, { signal }));
    if (!res.body) throw new Error("Missing listing stream");
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) throw new Error("Listing ended without a completion record");
        buffer += decoder.decode(value, { stream: true });
        let end: number;
        while ((end = buffer.indexOf("\n")) >= 0) {
          const row: StreamEntry = JSON.parse(buffer.slice(0, end));
          buffer = buffer.slice(end + 1);
          if (row.done) return;
          if (row.failure) throw new FilegateError(res.status, row.failure);
          if (!row.entry) throw new Error("Invalid listing record");
          yield row.entry;
        }
      }
    } finally {
      await reader.cancel();
      reader.releaseLock();
    }
  }
  contentRaw(path: Path, options: RequestInit = {}) {
    return this.raw("GET", "content", name(path), options);
  }
  async read(path: Path, options?: RequestInit) {
    return checked(await this.contentRaw(path, options));
  }
  async write(path: Path, body: BodyInit, overwrite = false, signal?: AbortSignal): Promise<Node> {
    const res = await this.raw("PUT", "content", { ...name(path), overwrite }, { body, signal });
    return (await checked(res)).json();
  }
  mkdir(path: Path, options: DirectoryOptions = {}): Promise<Node> {
    return this.json("POST", "directories", {}, { ...options, ...name(path) });
  }
  move(path: Path, target: Path): Promise<Node> {
    return this.json("POST", "move", {}, { ...name(path), target: name(target) });
  }
  copy(path: Path, target: Path, recursive = false): Promise<Node> {
    return this.json("POST", "copy", {}, { ...name(path), target: name(target), recursive });
  }
  async remove(path: Path, recursive = false) {
    await checked(await this.raw("DELETE", "entries", { ...name(path), recursive }));
  }
  setOwnership(path: Path, options: Ownership): Promise<Node> {
    return this.json("PATCH", "ownership", name(path), options);
  }
  getACL(path: Path, scope: ACLScope): Promise<ACL> {
    return this.json("GET", "acl", { ...name(path), scope });
  }
  setACL(path: Path, scope: ACLScope, acl: ACL): Promise<ACL> {
    return this.json("PUT", "acl", { ...name(path), scope }, acl);
  }
  async clearDefaultACL(path: Path) {
    await checked(await this.raw("DELETE", "acl", { ...name(path), scope: "default" }));
  }

  directDownload(path: Path, options: LeaseOptions = {}): Promise<DirectURL> {
    return this.json("POST", "downloads/direct", {}, { ...options, ...name(path) });
  }
  directUpload(path: Path, size: number, options: WriteOptions = {}): Promise<DirectURL> {
    return this.json("POST", "uploads/direct", {}, { ...options, ...name(path), size });
  }
  createUpload(path: Path, size: number, options: Omit<WriteOptions, "overwrite"> = {}): Promise<Created> {
    return this.json("POST", "uploads", {}, { ...options, ...name(path), size });
  }
  upload(id: string): Promise<Upload> {
    return this.json("GET", uploadPath(id));
  }
  renew(id: string, options: LeaseOptions = {}): Promise<DirectURL> {
    return this.json("POST", uploadPath(id) + "/lease", {}, options);
  }
  commit(id: string): Promise<Node> {
    return this.json("POST", uploadPath(id) + "/commit", {}, {});
  }
  async abort(id: string) {
    await checked(await this.raw("DELETE", uploadPath(id)));
  }
}
