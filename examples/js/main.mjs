// An example: a note in the database and one as a file. Create an API key on
// the API page of an open storage, and set CHESSDB_API_KEY to it.
import { Client } from '../../sdk/js/chessdb.mjs';

const db = new Client(process.env.CHESSDB_URL ?? 'http://127.0.0.1:8347', process.env.CHESSDB_API_KEY);

const written = await db.sql(`CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, text TEXT); INSERT INTO notes (text) VALUES ('Hello')`);
console.log(`stored in ${written.games} chess games`);
const { results } = await db.sql('SELECT id, text FROM notes WHERE text = ?', ['Hello']);
console.log(results[0].rows);

await db.put('notes/hello.txt', 'Hello', 'text/plain');
console.log(new TextDecoder().decode(await db.get('notes/hello.txt')));
