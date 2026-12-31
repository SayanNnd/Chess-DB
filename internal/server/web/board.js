// The chessboard, and what each move carries.
import { button, copyButton, h, plural, prefs, save, sprite } from './dom.js';

const FILES = 'abcdefgh';
const NAMES = { k: 'king', q: 'queen', r: 'rook', b: 'bishop', n: 'knight', p: 'pawn' };
const START = 'rnbqkbnr' + 'p'.repeat(8) + ' '.repeat(32) + 'P'.repeat(8) + 'RNBQKBNR';
const square = name => (8 - Number(name[1])) * 8 + FILES.indexOf(name[0]);

function applyUCI(board, uci) {
  const next = [...board];
  const from = square(uci), to = square(uci.slice(2));
  const piece = board[from], kind = piece.toLowerCase();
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

// prepare adds to a game the position after each move, and to each move its
// first bit in the stream.
export function prepare(game) {
  if (game.positions) return game;
  game.positions = [[...START]];
  let bit = game.bitOffset;
  for (const move of game.moves) {
    move.bit = bit;
    bit += move.bits.length;
    game.positions.push(applyUCI(game.positions.at(-1), move.uci));
  }
  return game;
}

// createBoard returns a board and a function that shows a position on it. The
// piece that moved slides, when it is the next or the previous move.
export function createBoard() {
  const node = h('div', { class: 'board', role: 'img' });
  const words = h('p', { class: 'sr-only' });
  let last;
  function show(game, ply, text) {
    const flipped = prefs.side === 'black';
    const move = game.moves[ply - 1];
    const moved = move ? [square(move.uci), square(move.uci.slice(2))] : [];
    const placed = { White: [], Black: [] };
    const cells = [];
    for (let n = 0; n < 64; n++) {
      const i = flipped ? 63 - n : n;
      const row = i >> 3, col = i % 8, piece = game.positions[ply][i];
      const cell = h('div', { class: `${(row + col) % 2 ? 'd' : ''}${moved.includes(i) ? ' moved' : ''}` },
        prefs.coordinates && n % 8 === 0 && h('span', { class: 'rank' }, 8 - row),
        prefs.coordinates && n > 55 && h('span', { class: 'file' }, FILES[col]));
      if (piece !== ' ') {
        const kind = piece.toLowerCase();
        cell.append(sprite(`/pieces.svg#${kind}`, piece === kind ? 'piece b' : 'piece'));
        placed[piece === kind ? 'Black' : 'White'].push(`${NAMES[kind]} ${FILES[col]}${8 - row}`);
      }
      cells[i] = cell;
    }
    node.replaceChildren(...(flipped ? [...cells].reverse() : cells));
    const step = last?.game === game ? ply - last.ply : 0;
    if (Math.abs(step) === 1 && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
      let [from, to] = game.moves[Math.max(ply, last.ply) - 1].uci.match(/../g).map(square);
      if (step < 0) [from, to] = [to, from];
      const sign = flipped ? -125 : 125; // a piece is 80% of a square
      cells[to].querySelector('.piece')?.animate(
        [{ transform: `translate(${(from % 8 - to % 8) * sign}%, ${((from >> 3) - (to >> 3)) * sign}%)`, zIndex: 2 }, { transform: 'none', zIndex: 2 }],
        { duration: Math.min(180, prefs.speed * .6), easing: 'ease-out' });
    }
    last = { game, ply };
    node.setAttribute('aria-label', `Chessboard: ${text}`);
    words.textContent = `White: ${placed.White.join(', ')}. Black: ${placed.Black.join(', ')}.`;
  }
  return { node: h('div', {}, node, words), show };
}

// regions names the parts of a stream, from its own header.
function regions(bits) {
  const byte = i => parseInt(bits.slice(i * 8, i * 8 + 8).padEnd(8, '0'), 2);
  const format = String.fromCharCode(byte(0), byte(1), byte(2), byte(3));
  const end = 128 + 8 * parseInt(bits.slice(32, 96), 2);
  const content = format === 'CDB3' ? [['Nonce', 128, 224], ['Encrypted data', 224, end - 128], ['Authentication tag', end - 128, end]]
    : [[format === 'CDB2' ? 'Compressed data' : 'Data', 128, end]];
  return [['Format', 0, 32], ['Length', 32, 96], ['Checksum', 96, 128], ...content, ['Padding', end, Infinity]];
}

// replay shows games one move at a time.
export function replay(games, name) {
  const stream = games.flatMap(g => g.moves).map(m => m.bits).join('');
  const parts = regions(stream);
  let game, ply = 0, timer;

  const board = createBoard();
  const title = h('h3', { 'aria-live': 'polite' });
  const slider = h('input', { type: 'range', min: 0, 'aria-label': 'Move', oninput: () => { stop(); show(slider.valueAsNumber); } });
  const step = (label, iconName, to) => button('', { icon: iconName, label, cls: 'ghost', onclick: () => { stop(); show(to()); } });
  const back = [step('First position', 'chevrons-left', () => 0), step('Previous move', 'chevron-left', () => ply - 1)];
  const forward = [step('Next move', 'chevron-right', () => ply + 1), step('Last position', 'chevrons-right', () => Infinity)];
  const playSlot = h('span');
  const carried = h('div', { class: 'carried' });
  const moves = h('ol', { class: 'moves', 'aria-label': 'Moves' });
  const pgn = h('pre', { tabindex: 0, 'aria-label': 'PGN' });
  const picker = h('select', { class: 'select', 'aria-label': 'Game', onchange: () => { stop(); load(Number(picker.value)); } },
    games.map((g, i) => h('option', { value: i }, `Game ${i + 1} of ${games.length}`)));

  function drawPlay() {
    const had = playSlot.contains(document.activeElement);
    playSlot.replaceChildren(button('', { icon: timer ? 'pause' : 'play', label: timer ? 'Pause' : 'Play', onclick: () => { if (timer) stop(); else play(); } }));
    if (had) playSlot.firstChild.focus();
  }
  function play() {
    if (ply === game.moves.length) show(0);
    timer = setInterval(() => {
      if (!node.isConnected || ply === game.moves.length) return stop();
      show(ply + 1);
    }, prefs.speed);
    drawPlay();
  }
  function stop() {
    if (!timer) return;
    clearInterval(timer);
    timer = undefined;
    drawPlay();
  }

  function load(number) {
    game = prepare(games[number]);
    slider.max = game.moves.length;
    pgn.textContent = game.pgn;
    const rows = [];
    game.moves.forEach((move, i) => {
      if (i % 2 === 0) rows.push(h('li', {}, h('span', {}, `${i / 2 + 1}.`)));
      rows.at(-1).append(h('button', { type: 'button', onclick: () => { stop(); show(i + 1); } }, move.san));
    });
    moves.replaceChildren(...rows);
    show(0);
  }

  function show(target) {
    const total = game.moves.length;
    ply = Math.max(0, Math.min(total, target));
    const move = game.moves[ply - 1];
    const text = move ? `${Math.ceil(ply / 2)}${ply % 2 ? '.' : '...'} ${move.san}` : 'Start position';
    title.replaceChildren(text, h('small', {}, move ? ` move ${ply} of ${total}${ply === total ? `, result ${game.result}` : ''}` : ` ${plural(total, 'move')}`));
    slider.value = ply;
    slider.setAttribute('aria-valuetext', text);
    for (const b of back) b.disabled = ply === 0;
    for (const b of forward) b.disabled = ply === total;
    moves.querySelector('[aria-current]')?.removeAttribute('aria-current');
    const active = moves.querySelectorAll('button')[ply - 1];
    active?.setAttribute('aria-current', 'true');
    // scrollIntoView would also scroll the page.
    moves.scrollTop = active ? active.offsetTop - moves.clientHeight / 2 : 0;
    board.show(game, ply, text);
    drawBits(move);
  }

  function drawBits(move) {
    if (!move?.bits) {
      carried.replaceChildren(h('p', { class: 'muted' }, move ? 'Only one legal move here, so it carries nothing.'
        : `This game holds the data from bit ${game.bitOffset.toLocaleString()} of ${stream.length.toLocaleString()}. Step forward to see what each move carries.`));
      return;
    }
    const last = move.bit + move.bits.length;
    carried.replaceChildren(
      h('p', {}, h('code', { class: 'big' }, move.bits), h('span', { class: 'muted' }, ` choice ${parseInt(move.bits, 2) + 1} of ${move.legal} legal moves`)),
      ...parts.flatMap(([label, start, end]) => {
        const from = Math.max(start, move.bit), to = Math.min(end, last);
        if (from >= to) return [];
        const bytes = [];
        for (let i = Math.floor(from / 8); i * 8 < to && label !== 'Padding'; i++) {
          const text = stream.slice(i * 8, i * 8 + 8);
          const a = Math.max(0, from - i * 8), b = Math.min(8, to - i * 8);
          bytes.push(h('span', { class: 'byte' }, h('small', {}, `byte ${i.toLocaleString()}`), h('code', {}, text.slice(0, a), h('mark', {}, text.slice(a, b)), text.slice(b))));
        }
        return h('div', { class: 'part' }, h('span', {}, label), bytes);
      }));
  }

  const node = h('div', { class: 'replay', onkeydown: event => {
    const to = { ArrowLeft: ply - 1, ArrowRight: ply + 1 }[event.key];
    if (to === undefined || event.target.matches('input, select, pre')) return;
    event.preventDefault();
    stop();
    show(to);
  } },
    h('div', { class: 'stack' }, board.node, h('div', { class: 'controls' }, back, playSlot, forward, slider)),
    h('div', { class: 'stack aside' },
      h('div', { class: 'row between' }, title, picker), moves, carried,
      h('details', {}, h('summary', {}, 'PGN'), pgn, h('div', { class: 'row' },
        copyButton(() => game.pgn, 'Copy PGN'),
        button('Download', { icon: 'download', cls: 'ghost', onclick: () => save(new Blob([game.pgn]), `${name}-game-${games.indexOf(game) + 1}.pgn`) }),
        games.length > 1 && button(`Download all ${games.length}`, { icon: 'download', cls: 'ghost', onclick: () => save(new Blob([games.map(g => g.pgn).join('\n\n')]), `${name}.pgn`) })))));
  drawPlay();
  load(0);
  return node;
}
