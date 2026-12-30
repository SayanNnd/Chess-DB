/** Error for any non-success response. `status` is the HTTP status code. */
export class ChessDBError extends Error {
  constructor(status, message) {
    super(`chessdb: ${status}: ${message}`);
    this.name = 'ChessDBError';
    this.status = status;
  }
}

export class Client {
  #base;
  #token;

  constructor(baseURL, token) {
    this.#base = baseURL.replace(/\/+$/, '');
    this.#token = token;
  }

  /** Stores bytes (Uint8Array or string). Resolves to true if created, false if replaced. */
  async put(key, value, contentType = 'application/octet-stream') {
    const body = typeof value === 'string' ? new TextEncoder().encode(value) : value;
    const res = await this.#send('PUT', key, { body, headers: { 'Content-Type': contentType } });
    return res.status === 201;
  }

  /** Resolves to { value: Uint8Array, contentType: string }. */
  async get(key) {
    const res = await this.#send('GET', key);
    return {
      value: new Uint8Array(await res.arrayBuffer()),
      contentType: res.headers.get('Content-Type') ?? '',
    };
  }

  async delete(key) {
    await this.#send('DELETE', key);
  }

  async #send(method, key, { body, headers } = {}) {
    const res = await fetch(`${this.#base}/v1/keys/${encodeURIComponent(key)}`, {
      method,
      body,
      headers: { ...headers, Authorization: `Bearer ${this.#token}` },
      redirect: 'error', // never carry the token to another host
      signal: AbortSignal.timeout(30_000),
    });
    if (res.ok) return res;
    const detail = await res.json().catch(() => null);
    throw new ChessDBError(res.status, detail?.error ?? res.statusText);
  }
}
