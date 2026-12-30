// Run by TestClients against a server with a fake Lichess.
import assert from 'node:assert/strict';
import { Client, ChessDBError } from './chessdb.mjs';

const db = new Client(process.env.CHESSDB_URL, process.env.CHESSDB_API_KEY);
const values = [null, 1, 9007199254740993n, 1.5, 'Zoë', new Uint8Array([0, 255])];
assert.deepEqual((await db.sql('SELECT ?, ?, ?, ?, ?, ?', values)).results[0].rows, [values]);
assert.equal(await db.put('js/ä b?.bin', new Uint8Array([1, 0, 2])), false);
assert.deepEqual(await db.get('js/ä b?.bin'), new Uint8Array([1, 0, 2]));
assert.deepEqual((await db.files('js/')).map(f => f.name), ['js/ä b?.bin']);
await db.delete('js/ä b?.bin');
await assert.rejects(db.get('js/ä b?.bin'), e => e instanceof ChessDBError && e.status === 404);
