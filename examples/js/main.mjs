// Stores JSON under user:123, reads it back, and compares it.
import assert from 'node:assert/strict';
import { Client } from '../../sdk/js/chessdb.mjs';

const { CHESSDB_URL = 'http://127.0.0.1:8347' } = process.env;
const db = new Client(CHESSDB_URL);

const want = JSON.stringify({ name: 'Ada', client: 'js' });
await db.put('user:123', want, 'application/json');
const { value, contentType } = await db.get('user:123');
const got = new TextDecoder().decode(value);
assert.equal(got, want);
assert.equal(contentType, 'application/json');
console.log(`user:123 = ${got}`);
