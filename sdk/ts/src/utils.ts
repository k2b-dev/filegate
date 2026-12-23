import type { Failure, Node } from "./types.js";

export class FilegateError extends Error {
  readonly code: string;
  readonly completed?: number;
  constructor(
    readonly status: number,
    body: Failure,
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
  throw new FilegateError(res.status, body);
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
