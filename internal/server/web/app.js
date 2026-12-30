const $ = id => document.getElementById(id);
const MAX_BYTES = { local: 64 * 1024, lichess: 4 * 1024 };
const FILES = 'abcdefgh';
const GLYPHS = { k: '\u265A', q: '\u265B', r: '\u265C', b: '\u265D', n: '\u265E', p: '\u265F' };
const NAMES = { k: 'king', q: 'queen', r: 'rook', b: 'bishop', n: 'knight', p: 'pawn' };
const START = 'rnbqkbnr' + 'p'.repeat(8) + ' '.repeat(32) + 'P'.repeat(8) + 'RNBQKBNR';

let token = '';
let session = null; // AbortControllers: a superseded one marks its responses as stale
let valueLoad = null;
let gameLoad = null;
let keys = [];
let lichess = null; // {connected, user}, or null while unknown
let current = null; // {key, contentType, bytes, text}; bytes is null until loaded
let game = null;
let positions = [];
let ply = 0;

function el(tag, text = '', className = '') {
  const node = document.createElement(tag);
  node.textContent = text;
  node.className = className;
  return node;
}

function say(text, isError = false) {
  $('status').textContent = text;
  $('status').className = isError ? 'error' : '';
}

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// ---- HTTP ----

async function api(path, signal, options = {}) {
  let res;
  try {
    res = await fetch('/v1/' + path, {
      ...options,
      signal,
      cache: 'no-store',
      redirect: 'error',
      headers: { ...options.headers, Authorization: 'Bearer ' + token },
    });
  } catch (err) {
    if (signal.aborted) throw err;
    throw new Error('Could not reach the server. Check that it is running and try again.');
  }
  if (res.ok) return res;
  const body = await res.json().catch(() => ({}));
  const err = new Error(body.error || `The server returned status ${res.status}.`);
  err.status = res.status;
  throw err;
}

// Reports a failure unless the request was superseded. A 401 always ends the session.
function fail(err, signal, report = message => say(message, true)) {
  if (signal.aborted) return;
  if (err.status === 401) disconnect('Token rejected. It may be mistyped or revoked.', true);
  else report(err.message);
}

const keyPath = key => 'keys/' + encodeURIComponent(key);

// ---- Session and key list ----

async function loadKeys(signal) {
  const res = await api('keys', signal);
  const body = await res.json();
  signal.throwIfAborted();
  keys = body.keys ?? [];
  renderKeys();
}

function renderKeys() {
  $('empty').hidden = keys.length > 0;
  $('key-list').replaceChildren(...keys.map(item => {
    const button = el('button', item.key);
    button.type = 'button';
    button.append(el('small', `${plural(item.size, 'byte')}, ${plural(item.games, 'game')}, ${item.store === 'lichess' ? 'Lichess' : 'local'}`));
    if (item.key === current?.key) button.setAttribute('aria-current', 'true');
    button.addEventListener('click', () => openValue(item.key));
    const li = el('li');
    li.append(button);
    return li;
  }));
}

// ---- Lichess account ----

async function loadLichess(signal) {
  const res = await api('lichess', signal);
  const body = await res.json();
  signal.throwIfAborted();
  lichess = body;
  renderLichess();
}

function renderLichess() {
  const connected = Boolean(lichess?.connected);
  $('lichess-state').textContent = !lichess ? 'Status unknown. Use Refresh.' : connected
    ? `Connected as ${lichess.user}. New values go to private studies on that account.`
    : 'Not connected. Values are saved as files on this server.';
  $('lichess-connect').hidden = !lichess || connected;
  $('lichess-disconnect').hidden = !connected;
  $('lichess-link').hidden = true;
}

$('lichess-connect').addEventListener('click', async () => {
  const { signal } = session;
  $('lichess-connect').disabled = true;
  try {
    const { url } = await (await api('lichess', signal, { method: 'POST' })).json();
    signal.throwIfAborted();
    // A link, because browsers may block a tab opened after a request.
    $('lichess-link').href = url;
    $('lichess-link').hidden = false;
    $('lichess-connect').hidden = true;
    $('lichess-link').focus();
    say('Approve access on Lichess, then come back to this tab.');
  } catch (err) {
    fail(err, signal);
  } finally {
    $('lichess-connect').disabled = false;
  }
});

// Returning from the Lichess tab shows the new state.
window.addEventListener('focus', async () => {
  if ($('lichess-link').hidden || !token) return;
  const { signal } = session;
  try {
    const { connected, user } = await (await api('lichess', signal)).json();
    signal.throwIfAborted();
    if (!connected) return;
    lichess = { connected, user };
    renderLichess();
    say(`Lichess connected as ${user}.`);
  } catch (err) {
    fail(err, signal);
  }
});

$('lichess-disconnect').addEventListener('click', async () => {
  if (!confirm('Disconnect Lichess? Values stored there stay in your account, but cannot be opened until you reconnect.')) return;
  const { signal } = session;
  $('lichess-disconnect').disabled = true;
  try {
    await api('lichess', signal, { method: 'DELETE' });
    await loadLichess(signal);
    say('Lichess disconnected and its access revoked.');
    $('lichess-connect').focus();
  } catch (err) {
    fail(err, signal);
  } finally {
    $('lichess-disconnect').disabled = false;
  }
});

$('connect').addEventListener('submit', async event => {
  event.preventDefault();
  const button = event.submitter ?? $('connect').querySelector('button');
  const candidate = $('token').value.trim();
  if (!/^[\x21-\x7e]+$/.test(candidate)) return say('That token contains invalid characters.', true);
  token = candidate;
  session = new AbortController();
  const { signal } = session;
  button.disabled = true;
  say('Connecting.');
  try {
    await loadKeys(signal);
    await loadLichess(signal);
    $('token').value = '';
    $('connect').hidden = true;
    $('workspace').hidden = $('disconnect').hidden = false;
    $('new').focus();
    say(`Connected. ${plural(keys.length, 'key')}.`);
  } catch (err) {
    fail(err, signal);
  } finally {
    button.disabled = false;
  }
});

function disconnect(message, isError = false) {
  session?.abort();
  token = '';
  keys = [];
  lichess = null;
  closeValue();
  renderKeys();
  if ($('editor').open) $('editor').close();
  $('editor-form').reset();
  $('connect').hidden = false;
  $('workspace').hidden = $('disconnect').hidden = true;
  $('token').focus();
  say(message, isError);
}
$('disconnect').addEventListener('click', () => disconnect('Signed out.'));

$('refresh').addEventListener('click', async () => {
  const { signal } = session;
  $('refresh').disabled = true;
  try {
    await loadKeys(signal);
    await loadLichess(signal);
    say(`Refreshed. ${plural(keys.length, 'key')}.`);
  } catch (err) {
    fail(err, signal);
  } finally {
    $('refresh').disabled = false;
  }
});

// ---- Value ----

function closeValue() {
  valueLoad?.abort();
  gameLoad?.abort();
  current = game = null;
  positions = [];
  $('value').hidden = $('replay').hidden = true;
  $('placeholder').hidden = false;
  for (const id of ['value-title', 'value-meta', 'value-body', 'pgn', 'moves', 'board', 'board-text',
    'facts', 'segments', 'move-title', 'game']) $(id).replaceChildren();
}

async function openValue(key) {
  closeValue();
  valueLoad = new AbortController();
  const { signal } = valueLoad;
  const item = keys.find(item => item.key === key);
  current = { key, contentType: '', bytes: null, text: null, store: item?.store };
  for (const button of $('key-list').querySelectorAll('button')) {
    button.toggleAttribute('aria-current', false);
    if (button.firstChild.data === key) button.setAttribute('aria-current', 'true');
  }
  $('placeholder').hidden = true;
  $('value').hidden = false;
  $('value-title').textContent = key;
  $('value-body').hidden = $('download').disabled = $('replace').disabled = true;
  const remote = current.store === 'lichess';
  $('value-store').textContent = remote ? 'in a private study on Lichess.' : 'in files on this server.';
  $('value-link').hidden = !remote;
  if (remote) $('value-link').href = item.url;
  $('value-meta').textContent = remote ? 'Fetching the games from Lichess and decoding them.' : 'Loading.';
  try {
    const res = await api(keyPath(key), signal);
    const bytes = new Uint8Array(await res.arrayBuffer());
    signal.throwIfAborted();
    current.bytes = bytes;
    current.contentType = res.headers.get('Content-Type') ?? '';
    try {
      current.text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes);
    } catch { /* not UTF-8: shown as hex */ }
    const kind = bytes.length === 0 ? 'empty value' : current.text === null ? 'binary, shown as hex' : 'UTF-8 text';
    $('value-meta').textContent = `${current.contentType || 'No content type'}, ${plural(bytes.length, 'byte')}, ${kind}`;
    $('value-body').textContent = current.text ?? hexDump(bytes);
    $('value-body').className = current.text === null ? '' : 'wrap';
    $('value-body').hidden = bytes.length === 0;
    $('download').disabled = $('replace').disabled = false;
    say(`Opened ${key}.`);
    loadGame(1);
  } catch (err) {
    fail(err, signal, message => {
      $('value-meta').textContent = 'The value could not be loaded.';
      $('replace').disabled = false;
      say(`${key}: ${message}`, true);
    });
  }
}

const hex = byte => byte.toString(16).padStart(2, '0');
const isPrintable = byte => byte > 32 && byte < 127;

function hexDump(bytes) {
  const lines = [];
  for (let i = 0; i < Math.min(bytes.length, 512); i += 16) {
    const row = [...bytes.subarray(i, Math.min(i + 16, 512))];
    lines.push(`${i.toString(16).padStart(4, '0')}  ${row.map(hex).join(' ').padEnd(47)}  ` +
      row.map(b => isPrintable(b) ? String.fromCharCode(b) : '.').join(''));
  }
  if (bytes.length > 512) lines.push(`${bytes.length - 512} more bytes. Download to see all.`);
  return lines.join('\n');
}

function download(data, name) {
  const url = URL.createObjectURL(new Blob([data], { type: 'application/octet-stream' }));
  const link = el('a');
  link.href = url;
  link.download = name.replaceAll(':', '_');
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
$('download').addEventListener('click', () => download(current.bytes, current.key));

$('delete').addEventListener('click', async () => {
  const { key } = current;
  if (!confirm(`Delete "${key}"? This cannot be undone here. ${current.store === 'lichess'
    ? 'Its chapters are deleted from Lichess, and the empty study is kept for reuse.'
    : 'Its PGN files stay on the server.'}`)) return;
  const { signal } = session;
  $('delete').disabled = true;
  if (current.store === 'lichess') say(`Deleting ${key} from Lichess.`);
  try {
    await api(keyPath(key), signal, { method: 'DELETE' });
    signal.throwIfAborted();
    if (current?.key === key) {
      closeValue();
      $('new').focus();
    }
    keys = keys.filter(item => item.key !== key);
    renderKeys();
    say(`Deleted ${key}.`);
  } catch (err) {
    fail(err, signal);
  } finally {
    $('delete').disabled = false;
  }
});

// ---- Editor ----

let replacing = false;
let saving = false;

function openEditor(value) {
  replacing = Boolean(value);
  $('editor-form').reset();
  $('editor-title').textContent = replacing ? 'Replace value' : 'New value';
  $('save').textContent = replacing ? 'Replace' : 'Store';
  $('editor-error').textContent = '';
  $('store-field').hidden = !lichess?.connected;
  $('store').value = lichess?.connected && value?.store !== 'local' ? 'lichess' : 'local';
  $('key').readOnly = replacing;
  $('key').value = value?.key ?? '';
  $('type').value = value?.contentType || 'application/json';
  $('text').value = value?.text ?? '';
  // Binary (or unreadable) values cannot be edited as text.
  $('from-file').checked = replacing && value.text === null;
  $('from-text').checked = !$('from-file').checked;
  showSource();
  $('editor').showModal();
  if (replacing) $($('from-file').checked ? 'file' : 'text').focus();
}

function showSource() {
  $('text-field').hidden = $('from-file').checked;
  $('file-field').hidden = $('from-text').checked;
  $('file').required = $('from-file').checked;
}

$('new').addEventListener('click', () => openEditor(null));
$('replace').addEventListener('click', () => openEditor(current));
$('from-text').addEventListener('change', showSource);
$('from-file').addEventListener('change', showSource);
$('file').addEventListener('change', () => {
  const file = $('file').files[0];
  if (file) $('type').value = file.type || 'application/octet-stream';
});
$('cancel').addEventListener('click', () => $('editor').close());
$('editor').addEventListener('cancel', event => { if (saving) event.preventDefault(); });

$('editor-form').addEventListener('submit', async event => {
  event.preventDefault();
  if (saving) return;
  const { signal } = session;
  const showError = message => { $('editor-error').textContent = message; };
  showError('');
  const key = $('key').value;
  const contentType = $('type').value.trim();
  if (!/^[\x20-\x7e]+$/.test(contentType)) return showError('Enter a content type using plain ASCII characters.');
  saving = $('save').disabled = $('cancel').disabled = true;
  try {
    const body = $('from-file').checked ? $('file').files[0] : new TextEncoder().encode($('text').value);
    const size = body.size ?? body.length;
    const store = $('store').value;
    const limit = MAX_BYTES[store];
    if (size > limit) return showError(`That is ${size.toLocaleString()} bytes. The limit is ${limit.toLocaleString()}.`);
    if (!replacing) {
      // PUT has no create-only mode, so check a fresh list first. A write racing this check still wins or loses last.
      await loadKeys(signal);
      if (keys.some(item => item.key === key) &&
        !confirm(`"${key}" already exists. Replace its value?`)) return showError('Not stored. Choose a different key.');
    }
    $('editor-progress').textContent = store === 'lichess'
      ? 'Uploading to Lichess, then reading it back to check it. Large values can take a minute.' : 'Storing.';
    const res = await api(`${keyPath(key)}?store=${store}`, signal, { method: 'PUT', body, headers: { 'Content-Type': contentType } });
    signal.throwIfAborted();
    $('editor').close();
    await loadKeys(signal);
    await openValue(key);
    if (current?.key === key && current.bytes) {
      say(`${res.status === 201 ? 'Stored' : 'Replaced'} ${key}.`);
      $('value-title').focus();
    }
  } catch (err) {
    fail(err, signal, $('editor').open ? showError : undefined);
  } finally {
    $('editor-progress').textContent = '';
    saving = $('save').disabled = $('cancel').disabled = false;
  }
});

// ---- Replay ----

const square = name => (8 - Number(name[1])) * 8 + FILES.indexOf(name[0]);

function applyUCI(board, uci) {
  const next = [...board];
  const from = square(uci);
  const to = square(uci.slice(2));
  const piece = board[from];
  const kind = piece.toLowerCase();
  next[from] = ' ';
  next[to] = piece;
  // A pawn changing file onto an empty square is an en passant capture.
  if (kind === 'p' && from % 8 !== to % 8 && board[to] === ' ') next[from - from % 8 + to % 8] = ' ';
  if (kind === 'k' && Math.abs(from - to) === 2) {
    const rook = to > from ? from + 3 : from - 4;
    next[(from + to) / 2] = board[rook];
    next[rook] = ' ';
  }
  if (uci.length === 5) next[to] = piece === 'P' ? uci[4].toUpperCase() : uci[4];
  return next;
}

async function loadGame(number) {
  gameLoad?.abort();
  gameLoad = new AbortController();
  const { signal } = gameLoad;
  $('replay').hidden = false;
  $('replay-body').setAttribute('aria-busy', 'true');
  try {
    const res = await api(`${keyPath(current.key)}/games/${number}`, signal);
    const loaded = await res.json();
    signal.throwIfAborted();
    game = loaded;
    positions = [[...START]];
    let bit = game.bitOffset;
    for (const move of game.moves) {
      move.bit = bit;
      bit += move.bits.length;
      positions.push(applyUCI(positions.at(-1), move.uci));
    }
    renderGame();
  } catch (err) {
    fail(err, signal, message => {
      if (game) $('game').value = game.game;
      else $('replay').hidden = true;
      say(`Game ${number}: ${message}`, true);
    });
  } finally {
    if (!signal.aborted) $('replay-body').removeAttribute('aria-busy');
  }
}

function renderGame() {
  $('game').replaceChildren(...Array.from({ length: game.games }, (_, i) => {
    const option = el('option', `${i + 1} of ${game.games}`);
    option.value = i + 1;
    return option;
  }));
  $('game').value = game.game;
  $('ply').max = game.moves.length;
  $('pgn').textContent = game.pgn;
  const rows = [];
  game.moves.forEach((move, i) => {
    if (i % 2 === 0) {
      rows.push(el('li'));
      rows.at(-1).append(el('span', `${i / 2 + 1}.`));
    }
    const button = el('button', move.san);
    button.type = 'button';
    button.addEventListener('click', () => showPly(i + 1));
    rows.at(-1).append(button);
  });
  $('moves').replaceChildren(...rows);
  showPly(0);
}

function showPly(target) {
  if (!game) return;
  const total = game.moves.length;
  ply = Math.max(0, Math.min(total, target));
  const move = game.moves[ply - 1];
  const title = move
    ? `${Math.ceil(ply / 2)}${ply % 2 ? '.' : '...'} ${move.san}, half-move ${ply} of ${total}`
    : `Start position, ${plural(total, 'half-move')}`;
  $('move-title').textContent = title + (ply === total && ply ? `, result ${game.result}` : '');
  $('ply').value = ply;
  $('ply').setAttribute('aria-valuetext', title);
  for (const id of ['first', 'prev']) $(id).setAttribute('aria-disabled', ply === 0);
  for (const id of ['next', 'last']) $(id).setAttribute('aria-disabled', ply === total);

  $('moves').querySelector('[aria-current]')?.removeAttribute('aria-current');
  const active = $('moves').querySelectorAll('button')[ply - 1];
  active?.setAttribute('aria-current', 'true');
  // scrollIntoView would also scroll the page.
  $('moves').scrollTop = active ? active.offsetTop - $('moves').clientHeight / 2 : 0;

  renderBoard(positions[ply], move, title);
  renderEncoding(move);
}

function renderBoard(board, move, title) {
  const moved = move ? [square(move.uci), square(move.uci.slice(2))] : [];
  const placed = { White: [], Black: [] };
  $('board').replaceChildren(...board.map((piece, i) => {
    const row = Math.floor(i / 8);
    const col = i % 8;
    const cell = el('div', '', (row + col) % 2 ? 'dark' : '');
    if (moved.includes(i)) cell.classList.add('moved');
    if (col === 0) cell.append(el('span', 8 - row, 'rank'));
    if (row === 7) cell.append(el('span', FILES[col], 'file'));
    if (piece !== ' ') {
      const kind = piece.toLowerCase();
      const isWhite = piece !== kind;
      cell.append(el('span', GLYPHS[kind] + '\uFE0E', isWhite ? 'piece white' : 'piece'));
      placed[isWhite ? 'White' : 'Black'].push(`${NAMES[kind]} ${FILES[col]}${8 - row}`);
    }
    return cell;
  }));
  $('board').setAttribute('aria-label', `Chessboard: ${title}`);
  $('board-text').textContent = `White: ${placed.White.join(', ')}. Black: ${placed.Black.join(', ')}.`;
}

function renderEncoding(move) {
  const facts = move ? [
    ['Legal moves', move.legal],
    ['Index in sorted list', parseInt(move.bits || '0', 2)],
    ['Bits carried', move.bits.length],
    ['UCI', move.uci],
  ] : [];
  $('facts').replaceChildren(...facts.flatMap(([name, value]) => [el('dt', name), el('dd', value)]));
  if (!move) {
    $('segments').replaceChildren(el('p', `This game starts at stream bit ${game.bitOffset}. Step forward to see the bits each move carries.`, 'hint'));
  } else if (!move.bits) {
    $('segments').replaceChildren(el('p', 'Forced move: with one legal choice it carries no bits.', 'hint'));
  } else {
    $('segments').replaceChildren(...segments(move).flatMap(renderSegment));
  }
}

// Splits a move's bits by the part of the stream they belong to.
function segments(move) {
  const payloadEnd = 128 + current.bytes.length * 8;
  const regions = [
    ['Magic "CDB1"', 0, 32],
    ['Payload length', 32, 96],
    ['CRC32', 96, 128],
    ['Payload', 128, payloadEnd],
    ['Padding', payloadEnd, Infinity],
  ];
  const moveEnd = move.bit + move.bits.length;
  return regions.flatMap(([name, start, end]) => {
    const from = Math.max(start, move.bit);
    const to = Math.min(end, moveEnd);
    return from < to ? [{ name, from, to, bits: move.bits.slice(from - move.bit, to - move.bit) }] : [];
  });
}

function renderSegment({ name, from, to, bits }) {
  const line = el('p');
  const range = to - from === 1 ? `bit ${from}` : `bits ${from} to ${to - 1}`;
  line.append(el('strong', name), ` ${range}: `, el('code', bits));
  if (name !== 'Payload') return [line];
  const lines = [line];
  for (let i = Math.floor((from - 128) / 8); 128 + i * 8 < to; i++) {
    const byte = current.bytes[i];
    const first = 128 + i * 8;
    const binary = byte.toString(2).padStart(8, '0');
    const a = Math.max(0, from - first);
    const b = Math.min(8, to - first);
    const code = el('code', binary.slice(0, a));
    code.append(el('mark', binary.slice(a, b)), binary.slice(b));
    const detail = el('p', '', 'hint');
    detail.append(`Payload byte ${i}: 0x${hex(byte)}${isPrintable(byte) ? ` "${String.fromCharCode(byte)}"` : ''} `, code);
    lines.push(detail);
  }
  return lines;
}

$('game').addEventListener('change', () => loadGame(Number($('game').value)));
$('ply').addEventListener('input', () => showPly($('ply').valueAsNumber));
$('first').addEventListener('click', () => showPly(0));
$('prev').addEventListener('click', () => showPly(ply - 1));
$('next').addEventListener('click', () => showPly(ply + 1));
$('last').addEventListener('click', () => showPly(Infinity));
$('download-pgn').addEventListener('click', () => download(game.pgn, `${game.key}-${game.game}.pgn`));
$('copy-pgn').addEventListener('click', async () => {
  try {
    await navigator.clipboard.writeText(game.pgn);
    say('PGN copied.');
  } catch {
    say('Copying is blocked by the browser. Use Download instead.', true);
  }
});
