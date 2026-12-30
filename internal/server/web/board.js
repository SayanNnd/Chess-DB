// The replay board, and what each move carries.
import { h, plural, copy, save, say } from './dom.js';

const FILES = 'abcdefgh';
const GLYPHS = { k: '\u265A', q: '\u265B', r: '\u265C', b: '\u265D', n: '\u265E', p: '\u265F' };
const NAMES = { k: 'king', q: 'queen', r: 'rook', b: 'bishop', n: 'knight', p: 'pawn' };
const START = 'rnbqkbnr' + 'p'.repeat(8) + ' '.repeat(32) + 'P'.repeat(8) + 'RNBQKBNR';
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

// regions names the parts of a stream, from its own header.
function regions(bits) {
  const byte = i => parseInt(bits.slice(i * 8, i * 8 + 8).padEnd(8, '0'), 2);
  const format = String.fromCharCode(byte(0), byte(1), byte(2), byte(3));
  const end = 128 + 8 * parseInt(bits.slice(32, 96), 2);
  const content = format === 'CDB3' ? [['Nonce', 128, 224], ['Encrypted data', 224, end - 128], ['Authentication tag', end - 128, end]]
    : [[format === 'CDB2' ? 'Compressed data' : 'Data', 128, end]];
  return [['Format', 0, 32], ['Length', 32, 96], ['CRC32', 96, 128], ...content, ['Padding', end, Infinity]];
}

// replay returns an element that shows games one move at a time, first the move at a bit.
export function replay(games, name, bit = 0) {
  const stream = games.flatMap(g => g.moves).map(m => m.bits).join('');
  const parts = regions(stream);
  let game, positions, ply;

  const board = h('div', { class: 'board', role: 'img' });
  const boardText = h('p', { class: 'sr-only' });
  const title = h('h3', { 'aria-live': 'polite' });
  const slider = h('input', { type: 'range', min: 0, 'aria-label': 'Half-move', oninput: () => show(slider.valueAsNumber) });
  const step = (label, text, to) => h('button', { 'aria-label': label, onclick: () => show(to()) }, text);
  const back = [step('First position', '\u23EE\uFE0E', () => 0), step('Previous move', '\u2190', () => ply - 1)];
  const forward = [step('Next move', '\u2192', () => ply + 1), step('Last position', '\u23ED\uFE0E', () => Infinity)];
  const facts = h('dl', { class: 'facts' });
  const carried = h('div', { class: 'carried' });
  const moves = h('ol', { class: 'moves', 'aria-label': 'Moves' });
  const pgn = h('pre', { tabindex: 0 });
  const picker = h('select', { 'aria-label': 'Game', onchange: () => load(Number(picker.value)) },
    games.map((g, i) => h('option', { value: i }, `Game ${i + 1} of ${games.length}`)));

  function load(number) {
    game = games[number];
    positions = [[...START]];
    let bit = game.bitOffset;
    for (const move of game.moves) {
      move.bit = bit;
      bit += move.bits.length;
      positions.push(applyUCI(positions.at(-1), move.uci));
    }
    slider.max = game.moves.length;
    pgn.textContent = game.pgn;
    const rows = [];
    game.moves.forEach((move, i) => {
      if (i % 2 === 0) rows.push(h('li', {}, h('span', {}, `${i / 2 + 1}.`)));
      rows.at(-1).append(h('button', { onclick: () => show(i + 1) }, move.san));
    });
    moves.replaceChildren(...rows);
    show(0);
  }

  function show(target) {
    const total = game.moves.length;
    ply = Math.max(0, Math.min(total, target));
    const move = game.moves[ply - 1];
    const text = move ? `${Math.ceil(ply / 2)}${ply % 2 ? '.' : '...'} ${move.san}, half-move ${ply} of ${total}` : `Start position, ${plural(total, 'half-move')}`;
    title.textContent = text + (ply === total && ply ? `, result ${game.result}` : '');
    slider.value = ply;
    slider.setAttribute('aria-valuetext', text);
    for (const b of back) b.setAttribute('aria-disabled', ply === 0);
    for (const b of forward) b.setAttribute('aria-disabled', ply === total);
    moves.querySelector('[aria-current]')?.removeAttribute('aria-current');
    const active = moves.querySelectorAll('button')[ply - 1];
    active?.setAttribute('aria-current', 'true');
    // scrollIntoView would also scroll the page.
    moves.scrollTop = active ? active.offsetTop - moves.clientHeight / 2 : 0;
    drawBoard(positions[ply], move, text);
    drawBits(move);
  }

  function drawBoard(pieces, move, text) {
    const moved = move ? [square(move.uci), square(move.uci.slice(2))] : [];
    const placed = { White: [], Black: [] };
    board.replaceChildren(...pieces.map((piece, i) => {
      const row = Math.floor(i / 8), col = i % 8;
      const cell = h('div', { class: `${(row + col) % 2 ? 'dark' : ''} ${moved.includes(i) ? 'moved' : ''}` },
        col === 0 && h('span', { class: 'rank' }, 8 - row), row === 7 && h('span', { class: 'file' }, FILES[col]));
      if (piece !== ' ') {
        const kind = piece.toLowerCase(), isWhite = piece !== kind;
        cell.append(h('span', { class: isWhite ? 'piece white' : 'piece' }, GLYPHS[kind] + '\uFE0E'));
        placed[isWhite ? 'White' : 'Black'].push(`${NAMES[kind]} ${FILES[col]}${8 - row}`);
      }
      return cell;
    }));
    board.setAttribute('aria-label', `Chessboard: ${text}`);
    boardText.textContent = `White: ${placed.White.join(', ')}. Black: ${placed.Black.join(', ')}.`;
  }

  function drawBits(move) {
    facts.replaceChildren(...(move ? [['Legal moves', move.legal], ['Place in the sorted list', parseInt(move.bits || '0', 2)],
      ['Bits carried', move.bits.length], ['Move', move.uci]] : []).flatMap(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]));
    if (!move || !move.bits) {
      carried.replaceChildren(h('p', { class: 'hint' }, move ? 'Only one legal move, so it carries nothing.'
        : `This game starts at bit ${game.bitOffset.toLocaleString()} of ${stream.length.toLocaleString()}. Step forward to see what each move carries.`));
      return;
    }
    const last = move.bit + move.bits.length;
    carried.replaceChildren(...parts.flatMap(([label, start, end]) => {
      const from = Math.max(start, move.bit), to = Math.min(end, last);
      if (from >= to) return [];
      const bytes = [];
      for (let i = Math.floor(from / 8); i * 8 < to && label !== 'Padding'; i++) {
        const text = stream.slice(i * 8, i * 8 + 8);
        const a = Math.max(0, from - i * 8), b = Math.min(8, to - i * 8);
        const value = parseInt(text, 2);
        bytes.push(h('p', { class: 'hint' }, `Byte ${i}: `, h('code', {}, text.slice(0, a), h('mark', {}, text.slice(a, b)), text.slice(b)),
          ` = ${value}${value > 32 && value < 127 && !label.startsWith('En') ? `, "${String.fromCharCode(value)}"` : ''}`));
      }
      return [h('p', {}, h('strong', {}, label), ' ', h('code', {}, stream.slice(from, to))), ...bytes];
    }));
  }

  load(0);
  if (bit) show(game.moves.findIndex(m => m.bit + m.bits.length > bit) + 1);
  return h('div', { class: 'replay' },
    h('div', {}, board, boardText, slider, h('div', { class: 'controls' }, back, forward)),
    h('div', {}, h('div', { class: 'row' }, picker), title, facts, carried, moves,
      h('details', {}, h('summary', {}, 'PGN'), pgn, h('div', { class: 'row' },
        h('button', { onclick: () => copy(game.pgn) }, 'Copy'),
        h('button', { onclick: () => { save(new Blob([game.pgn]), `${name}-game-${games.indexOf(game) + 1}.pgn`); say('PGN saved.'); } }, 'Download'),
        h('button', { onclick: () => save(new Blob([games.map(g => g.pgn).join('\n\n')]), `${name}.pgn`) }, `Download all ${games.length}`)))));
}
