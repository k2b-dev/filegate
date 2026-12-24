/** No backend credentials are needed in this module. */
import { retryAfter, FilegateError } from "./utils.js";
export { FilegateError, putDirect } from "./utils.js";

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
  renew?: (signal?: AbortSignal) => Promise<string>;
  progress?: (sent: number, confirmed: number) => void;
}

export class TransferError extends Error {
  readonly retryable: boolean;

  constructor(readonly status: number, readonly retryAfterMs = 0) {
    super("Upload stopped (HTTP " + status + ")");
    this.retryable = status >= 500 || [0, 408, 409, 423, 429].includes(status);
  }
}

function renewLink(renew: NonNullable<ResumeOptions["renew"]>, signal?: AbortSignal) {
  if (!signal) return renew();
  return new Promise<string>((resolve, reject) => {
    signal.throwIfAborted();
    const cancel = () => reject(signal.reason);
    signal.addEventListener("abort", cancel, { once: true });
    Promise.resolve().then(() => {
      signal.throwIfAborted();
      return renew(signal);
    }).then(resolve, reject).finally(() => signal.removeEventListener("abort", cancel));
  });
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
      try {
        options.progress?.(offset + event.loaded, offset);
      } catch (error) {
        finish();
        reject(error);
        xhr.abort();
      }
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
  let renewed = false;
  let firstUse = false;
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
      if (offset > confirmed) {
        attempts = 0;
        renewed = false;
      }
      firstUse = false;
      confirmed = offset;
      options.progress?.(confirmed, confirmed);
      if (confirmed === file.size) return;
      probe = false;
      continue;
    }
    let failure: TransferError | undefined = new TransferError(status, retryAfter(result.header("Retry-After")));
    // Only a 401 on the very first use rejects a replacement outright.
    if (status === 401 && options.renew && renewed && !firstUse && attempts < retry.length) {
      if (failure.retryAfterMs > 2147483647) throw failure;
      await pause(Math.max(retry[attempts++], failure.retryAfterMs), options.signal);
      renewed = false;
    }
    while (status === 401 && options.renew && !renewed) {
      try {
        url = await renewLink(options.renew, options.signal);
        renewed = true;
        firstUse = true;
        failure = undefined;
        break;
      } catch (error) {
        options.signal?.throwIfAborted();
        if (error instanceof FilegateError) failure = new TransferError(error.status, error.retryAfterMs);
        else if (error instanceof TransferError) failure = error;
        else if (error instanceof TypeError || (error instanceof Error && error.name === "TimeoutError"))
          failure = new TransferError(0);
        else throw error;
        if (!failure.retryable || attempts >= retry.length || failure.retryAfterMs > 2147483647) throw failure;
        await pause(Math.max(retry[attempts++], failure.retryAfterMs), options.signal);
      }
    }
    if (failure) {
      firstUse = false;
      if (!failure.retryable || attempts >= retry.length || failure.retryAfterMs > 2147483647) throw failure;
      await pause(Math.max(retry[attempts++], failure.retryAfterMs), options.signal);
    }
    probe = true;
  }
}
