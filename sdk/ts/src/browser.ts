/** No backend credentials are needed in this module. */
export { putDirect } from "./utils.js";

export interface Source {
  size: number;
  name?: string;
  lastModified?: number;
}

export function sourceOf(file: Blob): Source {
  return typeof File !== "undefined" && file instanceof File
    ? { size: file.size, name: file.name, lastModified: file.lastModified }
    : { size: file.size };
}

export interface ResumeOptions {
  /** Supply the original descriptor when explicitly resuming a previous selection. */
  source?: Source;
  signal?: AbortSignal;
  chunkSize?: number;
  idleMs?: number;
  retryDelaysMs?: readonly number[];
  renew?: () => Promise<string>;
  progress?: (sent: number, confirmed: number) => void;
}

interface Reply {
  status: number;
  header: (name: string) => string | null;
}

function request(url: string, offset: number, chunk: Blob | undefined, idle: number, options: ResumeOptions) {
  return new Promise<Reply>((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    const signal = options.signal;
    signal?.throwIfAborted();
    xhr.open(chunk ? "PATCH" : "HEAD", url);
    xhr.withCredentials = false;
    xhr.setRequestHeader("Tus-Resumable", "1.0.0");
    if (chunk) {
      xhr.setRequestHeader("Content-Type", "application/offset+octet-stream");
      xhr.setRequestHeader("Upload-Offset", String(offset));
    }

    let timer: ReturnType<typeof setTimeout>;
    const reset = () => {
      clearTimeout(timer);
      timer = setTimeout(() => xhr.abort(), idle);
    };
    const cancel = () => xhr.abort();
    const finish = () => {
      clearTimeout(timer);
      signal?.removeEventListener("abort", cancel);
    };
    xhr.upload.onprogress = (event) => {
      reset();
      options.progress?.(offset + event.loaded, offset);
    };
    xhr.onload = () => {
      finish();
      resolve({ status: xhr.status, header: (key) => xhr.getResponseHeader(key) });
    };
    xhr.onerror =
      xhr.onabort =
      xhr.ontimeout =
        () => {
          finish();
          if (signal?.aborted) reject(signal.reason);
          else resolve({ status: 0, header: () => null });
        };
    signal?.addEventListener("abort", cancel, { once: true });
    reset();
    try {
      xhr.send(chunk);
    } catch {
      finish();
      reject(new Error("Cannot start upload request"));
    }
  });
}

function pause(ms: number, signal?: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    signal?.throwIfAborted();
    const cancel = () => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", cancel);
      resolve();
    }, ms);
    signal?.addEventListener("abort", cancel, { once: true });
  });
}

/** Resolves when all bytes are staged. Only the backend can publish them. */
export async function resume(url: string, file: Blob, options: ResumeOptions = {}): Promise<void> {
  const size = options.chunkSize ?? 8 * 1024 * 1024;
  const idle = options.idleMs ?? 300000;
  const retry = options.retryDelaysMs ?? [1000, 2000, 5000];
  if (
    !Number.isSafeInteger(size) ||
    size < 1 ||
    !Number.isInteger(idle) ||
    idle < 1 ||
    idle > 2147483647 ||
    retry.some((ms) => !Number.isInteger(ms) || ms < 0 || ms > 2147483647)
  )
    throw new RangeError("Invalid upload limits");
  const original = options.source;
  const current = sourceOf(file);
  if (
    original &&
    (original.size !== current.size ||
      original.name !== current.name ||
      original.lastModified !== current.lastModified)
  )
    throw new Error("Select the original upload source");

  let confirmed = -1;
  let attempts = 0;
  let probe = true;
  for (;;) {
    options.signal?.throwIfAborted();
    const chunk = probe ? undefined : file.slice(confirmed, confirmed + size);
    const result = await request(url, Math.max(confirmed, 0), chunk, idle, options);
    const status = result.status;
    if (status === 200 || status === 204) {
      const raw = result.header("Upload-Offset");
      const offset = Number(raw);
      if (
        result.header("Tus-Resumable") !== "1.0.0" ||
        raw !== String(offset) ||
        !Number.isSafeInteger(offset) ||
        offset < Math.max(0, confirmed) ||
        offset > file.size ||
        (probe && result.header("Upload-Length") !== String(file.size)) ||
        (chunk && (status !== 204 || offset !== confirmed + chunk.size))
      )
        throw new Error("Invalid tus response");
      if (confirmed < 0 && offset > 0 && !original)
        throw new Error("Confirm the original file before resuming");
      if (offset > confirmed) attempts = 0;
      confirmed = offset;
      options.progress?.(confirmed, confirmed);
      if (confirmed === file.size) return;
      probe = false;
      continue;
    }
    if (attempts >= retry.length) throw new Error("Upload retry limit reached (HTTP " + status + ")");
    let ms = retry[attempts++];
    if (status === 401 && options.renew) {
      url = await options.renew();
      ms = 0;
    } else if (status < 500 && ![0, 408, 409, 423, 429].includes(status)) {
      throw new Error("Upload rejected (HTTP " + status + ")");
    }
    const after = Number(result.header("Retry-After"));
    if (Number.isFinite(after)) ms = Math.max(ms, after * 1000);
    if (ms > 2147483647) throw new Error("Retry later");
    await pause(ms, options.signal);
    probe = true;
  }
}
