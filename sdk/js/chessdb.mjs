// A small client for the Chess-DB API, for Node. A client reaches one storage,
// the one its API key belongs to. The key gives full access to it, so keep it
// secret and out of web pages.

/**
 * Any answer other than success. /docs lists the codes. If waiting helps,
 * `retryAt` is a Date.
 */
export class ChessDBError extends Error {
  constructor(status, code, message, retryAt) {
    super(`chessdb: ${status}: ${message}`);
    this.name = 'ChessDBError';
    this.status = status;
    this.code = code;
    this.retryAt = retryAt && new Date(retryAt);
  }
}

// Integers past 2^53 become BigInt instead of losing digits.
const toValue = (_, value, context) => {
  if (Number.isInteger(value) && !Number.isSafeInteger(value) && /^-?\d+$/.test(context?.source ?? '')) return BigInt(context.source);
  if (typeof value?.base64 === 'string') return new Uint8Array(Buffer.from(value.base64, 'base64'));
  return value;
};
const toJSON = value => typeof value === 'bigint' ? JSON.rawJSON(String(value))
  : value instanceof Uint8Array ? { base64: Buffer.from(value).toString('base64') } : value;

const filePath = name => 'files/' + name.split('/').map(encodeURIComponent).join('/');

export class Client {
  #base;
  #key;

  /** The server is an address such as http://127.0.0.1:8347. */
  constructor(server, apiKey) {
    this.#base = server.replace(/\/+$/, '') + '/api/v1/';
    this.#key = apiKey;
  }

  /**
   * Runs one or more statements as one transaction. Resolves to
   * { results: [{ columns, rows, changes, lastInsertId }], commit, games }.
   */
  async sql(text, params = []) {
    const body = JSON.stringify({ sql: text, params: params.map(toJSON) });
    const res = await this.#send('POST', 'sql', body, 'application/json');
    return JSON.parse(await res.text(), toValue);
  }

  /** Lists the files whose names start with a prefix. */
  async files(prefix = '') {
    return (await (await this.#send('GET', 'files?prefix=' + encodeURIComponent(prefix))).json()).files;
  }

  /**
   * Stores a Uint8Array or string, or replaces it. A big file is refused with
   * status 413, unless `queue` is true: then the server sends it over several
   * days. Resolves to true if that is the case.
   */
  async put(name, data, contentType = 'application/octet-stream', { queue = false } = {}) {
    return (await this.#send('PUT', filePath(name) + (queue ? '?queue=1' : ''), data, contentType)).status === 202;
  }

  /** Resolves to a Uint8Array. */
  async get(name) {
    return new Uint8Array(await (await this.#send('GET', filePath(name))).arrayBuffer());
  }

  async delete(name) {
    await this.#send('DELETE', filePath(name));
  }

  async #send(method, path, body, contentType) {
    const res = await fetch(this.#base + path, {
      method,
      body,
      headers: { Authorization: `Bearer ${this.#key}`, ...(contentType && { 'Content-Type': contentType }) },
      redirect: 'error', // never carry the key to another host
      signal: AbortSignal.timeout(180_000), // a write goes to Lichess and back
    });
    if (res.ok) return res;
    const detail = await res.json().catch(() => null);
    throw new ChessDBError(res.status, detail?.code, detail?.error ?? res.statusText, detail?.retryAt);
  }
}
