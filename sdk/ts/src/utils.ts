import type { Failure, Node } from "./types.js";

export function streamOptions(body?: BodyInit | null): { duplex?: "half" } {
  return typeof ReadableStream !== "undefined" && body instanceof ReadableStream ? { duplex: "half" } : {};
}

export function retryAfter(value: string | null): number {
  if (!value) return 0;
  if (/^[0-9]+$/.test(value)) return Number(value) * 1000;
  const date = Date.parse(value);
  return Number.isFinite(date) ? Math.max(0, date - Date.now()) : 0;
}

export class FilegateError extends Error {
  readonly code: string;
  readonly completed?: number;
  constructor(
    readonly status: number,
    body: Failure,
    readonly retryAfterMs = 0,
  ) {
    super(body.message);
    this.code = body.error;
    this.completed = body.completed;
  }
}

export async function checked(res: Response): Promise<Response> {
  if (res.ok) return res;
  const body: Failure = await res
    .json()
    .catch(() => ({ error: "http_error", message: "Filegate request failed" }));
  throw new FilegateError(res.status, body, retryAfter(res.headers.get("Retry-After")));
}

export async function putDirect(
  url: string,
  body: BodyInit,
  options: { signal?: AbortSignal; fetch?: typeof fetch } = {},
): Promise<Node> {
  let res: Response;
  try {
    res = await (options.fetch ?? fetch)(url, {
      method: "PUT",
      ...streamOptions(body),
      body,
      credentials: "omit",
      referrerPolicy: "no-referrer",
      redirect: "error",
      signal: options.signal,
    });
  } catch {
    options.signal?.throwIfAborted();
    throw new Error("Direct upload interrupted. Check the destination before retrying.");
  }
  return (await checked(res)).json();
}
