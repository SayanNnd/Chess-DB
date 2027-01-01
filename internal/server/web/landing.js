// The first page, before Lichess is connected.
import { button, h, icon, json, linkButton, prefs } from './dom.js';
import { createBoard, prepare } from './board.js';
import { codeBlock } from './code.js';
import { app } from './core.js';
import { keeps } from './account.js';
import { sample } from './sample.js';

const HEADER = 128; // bits before the content: format, length, checksum

// demo turns what is typed into a game, with the same code that stores data.
function demo() {
  const board = createBoard();
  const letters = h('div', { class: 'letters' });
  const caption = h('p', { class: 'caption' });
  const count = h('span', { class: 'num muted' });
  const moves = h('p', { class: 'tape', 'aria-hidden': 'true' });
  const playSlot = h('span', { class: 'row' });
  const input = h('input', { class: 'input', id: 'try', maxlength: 48, value: 'Hello, chess', autocomplete: 'off', spellcheck: 'false', oninput: () => { clearTimeout(waiting); waiting = setTimeout(load, 250); } });
  let steps = [], at = 0, timer, waiting, request, cells = [], first = 0;

  async function load() {
    const text = input.value || ' ';
    request?.abort();
    request = new AbortController();
    let games;
    try {
      games = text === input.defaultValue ? [{ bitOffset: 0, moves: sample }]
        : (await json('POST', 'try', new Blob([text]), request.signal)).games;
    } catch (err) {
      if (err.name !== 'AbortError') caption.textContent = err.message;
      return;
    }
    steps = [];
    for (const game of games.map(prepare)) game.moves.forEach((move, i) => steps.push({ game, ply: i + 1, move }));
    const bits = steps.map(s => s.move.bits).join('');
    const raw = String.fromCharCode(parseInt(bits.slice(24, 32), 2)) === '1';
    const names = raw ? [...text].map(c => [c, new TextEncoder().encode(c).length])
      : Array.from({ length: parseInt(bits.slice(32, 96), 2) }, (_, i) => [parseInt(bits.slice(HEADER + i * 8, HEADER + i * 8 + 8), 2).toString(16).padStart(2, '0'), 1]);
    let bit = HEADER;
    cells = [];
    letters.replaceChildren(...names.map(([name, bytes]) => {
      const marks = Array.from({ length: bytes * 8 }, () => { const i = h('i', { class: bits[bit] === '1' ? 'one' : '' }); cells[bit++] = i; return i; });
      return h('span', { class: 'letter' }, h('b', {}, name === ' ' ? '\u00a0' : name), h('span', { class: 'bits' }, marks));
    }));
    first = steps.findIndex(s => s.move.bit + s.move.bits.length > HEADER);
    count.textContent = `${steps.length} moves`;
    show(first);
    play();
  }

  function show(target) {
    at = Math.max(0, Math.min(steps.length - 1, target));
    const { game, ply, move } = steps[at];
    board.show(game, ply, `move ${ply}, ${move.san}`);
    const end = move.bit + move.bits.length;
    cells.forEach((cell, bit) => {
      cell.classList.toggle('on', bit < end);
      cell.classList.toggle('now', bit >= move.bit && bit < end);
    });
    letters.querySelectorAll('.letter').forEach(node => node.classList.toggle('full', node.querySelector('i:last-child').classList.contains('on')));
    const from = Math.max(0, at - 5);
    moves.replaceChildren(...steps.slice(from, at + 1).map((s, i, all) => h('span', { class: i === all.length - 1 ? 'now' : '' }, s.move.san)));
    caption.replaceChildren(...at < first ? ['The first moves say how long the text is, and check it for errors.']
      : move.bits ? [h('b', {}, move.san), ' is one of ', h('b', {}, move.legal), ' legal moves here. Picking it writes ', h('code', {}, move.bits), '.'] : ['Only one legal move here, so it writes nothing.']);
  }
  function drawPlay() {
    const had = playSlot.contains(document.activeElement);
    const label = timer ? 'Pause' : at === steps.length - 1 ? 'Play again' : 'Play';
    playSlot.replaceChildren(button(label, { onclick: () => { if (timer) stop(); else play(true); } }));
    if (had) playSlot.firstChild.focus();
  }
  function play(asked) {
    clearInterval(timer);
    timer = undefined;
    // Nothing moves by itself for people who asked for that.
    if (!asked && matchMedia('(prefers-reduced-motion: reduce)').matches) { show(steps.length - 1); return drawPlay(); }
    if (at === steps.length - 1) show(first);
    timer = setInterval(() => {
      if (!input.isConnected) return stop();
      if (document.hidden) return;
      show(at + 1);
      if (at === steps.length - 1) stop();
    }, prefs.speed);
    drawPlay();
  }
  function stop() { clearInterval(timer); timer = undefined; drawPlay(); }

  load();
  return h('section', { class: 'demo', 'aria-label': 'Live demo' },
    board.node,
    h('div', { class: 'stack' },
      h('label', { class: 'field' }, 'Type something', input),
      letters, caption),
    h('div', { class: 'under' }, playSlot, moves, count));
}

const SQL = `CREATE TABLE openings (id INTEGER PRIMARY KEY, name TEXT, eco TEXT);
INSERT INTO openings (name, eco) VALUES ('Ruy Lopez', 'C60');

SELECT name FROM openings WHERE eco LIKE 'C%';`;

export function landing() {
  const connect = () => button(app.me.hosted === false ? 'Connect Lichess' : 'Sign in with Lichess', {
    cls: 'primary big', onclick: async event => {
      const node = event.currentTarget, label = node.textContent;
      node.textContent = 'Opening Lichess…';
      try {
        location.assign((await json('POST', 'login')).url);
      } finally {
        node.textContent = label;
      }
    },
  });
  const curl = `curl ${location.origin}/api/v1/sql \\
  -H "Authorization: Bearer $CHESSDB_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"sql": "SELECT name FROM openings WHERE eco = ?", "params": ["C60"]}'

curl ${location.origin}/api/v1/files/notes/hello.txt \\
  -H "Authorization: Bearer $CHESSDB_API_KEY" -T hello.txt`;
  return [
    h('section', { class: 'hero' },
      h('div', { class: 'pitch' },
        h('h1', {}, 'A SQL database stored as chess games'),
        h('p', { class: 'lead' }, 'Chess-DB encrypts your tables and files, turns them into legal chess moves, and keeps the games in private studies on your own Lichess account.'),
        h('div', { class: 'row' }, connect(), linkButton('Read the API docs', '/docs', { cls: 'big' })),
        h('p', { class: 'muted small' }, 'You allow it on lichess.org. It asks to read and write studies, nothing else.')),
      demo()),

    h('section', { class: 'block', id: 'how' },
      h('h2', {}, 'How a move holds data'),
      h('ol', { class: 'steps' },
        h('li', {}, h('h3', {}, 'Pack'), h('p', {}, 'A change to the database becomes a small log entry. It is compressed, then encrypted with a key that only you have.')),
        h('li', {}, h('h3', {}, 'Play'), h('p', {}, 'All legal moves of a position are sorted. With 20 of them, picking one writes 4 bits. One game holds about 97 bytes.')),
        h('li', {}, h('h3', {}, 'Keep'), h('p', {}, 'The games go into a private study on your Lichess account and are read back to check them. Your key gets everything back on any server.')))),

    h('section', { class: 'block pair' },
      h('div', {}, h('h2', {}, 'Real SQL'), h('p', {}, 'Each storage is a SQLite database: joins, indexes, triggers, transactions. It runs in memory, so reading does not wait for Lichess. A write takes a few seconds, because it is games.'),
        h('p', {}, 'Download the whole database as a SQLite file whenever you want.')),
      codeBlock('SQL', [['sql', 'SQL', SQL]])),

    h('section', { class: 'block' },
      h('div', { class: 'cards' },
        h('div', {}, icon('folder'), h('h3', {}, 'Files next to the tables'), h('p', {}, 'Every storage also holds files in folders. Upload a large file once and the server sends it in parts within your daily allowance.')),
        h('div', {}, icon('history'), h('h3', {}, 'Go back in time'), h('p', {}, 'Every write is a commit. Query the database as it was after any of them, and restore one. Restoring is a new commit, so nothing is lost.')),
        h('div', {}, icon('chess-knight'), h('h3', {}, 'Look at the games'), h('p', {}, 'Open any commit or file as a chess game and step through it, move by move, to see which bits each move carries.')))),

    h('section', { class: 'block pair flip' },
      h('div', {}, h('h2', {}, 'An API for your programs'), h('p', {}, 'Give each storage an API key and use it from anywhere with HTTP, or with the small clients for JavaScript, Python and Go. It works at any time, without opening the storage first.'),
        h('p', {}, h('a', { href: '/docs' }, 'Read the documentation'))),
      codeBlock('API', [['bash', 'curl', curl]])),

    h('section', { class: 'block', id: 'limits' },
      h('h2', {}, 'Small on purpose'),
      h('p', { class: 'lead' }, 'Lichess is free and runs on donations. The limits keep this experiment from being a burden, and working around them gets an account suspended.'),
      h('dl', { class: 'numbers' }, [['5 MiB', 'for an account'], ['1 MiB', 'for one file'], ['1,000', 'games a day'], ['5', 'storages']].map(([n, text]) => h('div', {}, h('dt', {}, text), h('dd', {}, n))))),

    h('section', { class: 'block pair top' },
      h('div', {}, h('h2', {}, 'What this server keeps'), h('p', {}, 'Your data lives on Lichess, encrypted. The server needs a little to find it again.')), keeps({ hosted: app.me.hosted !== false })),

    h('section', { class: 'block last' }, h('h2', {}, 'Store your first table'), h('p', { class: 'muted' }, 'You need a Lichess account and a safe place for the key.'), connect()),
  ];
}

export const footer = () => h('footer', { class: 'foot' },
  h('p', {}, 'An experiment, not a service to rely on. Not affiliated with or endorsed by Lichess.'),
  h('nav', { 'aria-label': 'Footer' }, h('a', { href: '/docs' }, 'API docs'), h('a', { href: 'https://github.com/SayanNnd/Chess-DB', target: '_blank', rel: 'noopener' }, 'Source code'), h('a', { href: 'https://lichess.org/patron', target: '_blank', rel: 'noopener' }, 'Donate to Lichess')));
