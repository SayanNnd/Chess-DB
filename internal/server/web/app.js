import { h, api, json, ask, copy, download, field, plural, save, say, size, when } from './dom.js';
import { replay } from './board.js';

const main = document.getElementById('main');
const side = document.getElementById('side');
let me = { storages: [] };
let page = new AbortController(); // aborted when another view takes over
const drafts = new Map(); // SQL text by storage, in memory only

const go = path => { location.hash = '#/' + path; };
const storage = id => me.storages.find(s => s.id === id);
const at = id => `storages/${id}/`;
const filePath = (id, name) => at(id) + 'files/' + name.split('/').map(encodeURIComponent).join('/');
const oops = err => { if (err.name !== 'AbortError') say(err.message, true); };
const act = work => async event => {
  const button = event?.currentTarget;
  if (button) button.disabled = true;
  try { await work(event); } catch (err) { oops(err); } finally { if (button) button.disabled = false; }
};

async function refresh() {
  me = { storages: [], ...await json('GET', 'me') };
  drawSide();
}

// ---- Frame ----

function drawSide() {
  const [view, id] = location.hash.slice(2).split('/');
  const link = (path, text, current, extra) => h('a', { href: '#/' + path, 'aria-current': current && 'page' }, text, extra);
  side.replaceChildren(
    h('a', { class: 'brand', href: '#/' }, h('img', { src: '/icon.svg', alt: '', width: 24, height: 24 }), 'Chess-DB'),
    ...(me.connected ? [
      link('', 'Overview', !view),
      h('p', { class: 'group' }, 'Storages'),
      h('div', { class: 'storages' }, me.storages.map(s => link(`s/${s.id}`, h('span', { class: 'name' }, s.name), view === 's' && id === s.id,
        h('small', {}, s.open ? 'open' : 'locked')))),
      h('button', { onclick: create }, 'New storage'),
      h('button', { onclick: () => openStorage() }, 'Open with a key'),
      h('p', { class: 'group' }, me.user),
      me.oldValues > 0 && link('old', 'Old values', view === 'old'),
      link('account', 'Account and limits', view === 'account'),
    ].filter(Boolean) : []));
}

function banners() {
  return [
    me.paused && 'The operator has paused all traffic to Lichess. Open storages can still be read. Nothing is lost.',
    me.suspended && 'This account is suspended. You can read and export your data, but not write.',
    me.waitingUntil && `Lichess asked for a pause. Waiting until ${when(me.waitingUntil)}.`,
  ].filter(Boolean).map(text => h('p', { class: 'banner' }, text));
}

async function route() {
  page.abort();
  page = new AbortController();
  const { signal } = page;
  const [view, id, tab = ''] = location.hash.slice(2).split('/');
  drawSide();
  let content;
  try {
    if (!me.connected) content = await welcome(signal);
    else if (view === 's' && storage(id)) content = await storagePage(storage(id), tab, signal);
    else if (view === 'old') content = await oldPage(signal);
    else if (view === 'account') content = accountPage();
    else content = overview();
  } catch (err) {
    if (signal.aborted) return;
    if (err.status === 423) { // the server was restarted, or it was locked elsewhere
      await refresh().catch(oops);
      if (storage(id) && !storage(id).open) return route();
    }
    content = [h('h1', {}, 'That did not work'), h('p', { class: 'error' }, err.message), h('div', {}, h('button', { onclick: route }, 'Try again'))];
  }
  if (signal.aborted) return;
  main.replaceChildren(...[banners(), content].flat(Infinity).filter(Boolean));
  document.title = `${main.querySelector('h1')?.textContent ?? 'Chess-DB'} - Chess-DB`;
}

// ---- Welcome and fair use ----

const connect = act(async () => { location.assign((await json('POST', 'login')).url); });

const keeps = () => h('details', { class: 'panel' }, h('summary', {}, 'What this server keeps'),
  h('ul', {},
    h('li', {}, 'Your Lichess username, and the permission to read and write your studies. It cannot play, chat or see your password.', me.hosted && ' It is stored encrypted.'),
    h('li', {}, 'The names of your storages, their study addresses and sizes, daily counts, and the last events. Not your data, file names or SQL.'),
    h('li', {}, 'Big files, encrypted, until all of their games are on Lichess.'),
    h('li', {}, 'Storage keys only in memory while a storage is open. Lichess sees only encrypted chess games.'),
    me.hosted && h('li', {}, 'The person who runs this server could read a storage while it is open here. If you do not trust them, run your own copy.')));

async function welcome(signal) {
  const { games } = await (await fetch('/sample.json', { signal })).json();
  return [
    h('h1', {}, 'A database made of chess games'),
    h('p', { class: 'lead' }, 'Chess-DB gives you SQL databases and file storage. It encrypts everything, turns it into legal chess games, and keeps them in private studies on your own Lichess account.'),
    h('div', {}, h('button', { class: 'primary big', onclick: connect }, me.hosted ? 'Sign in with Lichess' : 'Connect Lichess')),
    h('p', { class: 'hint' }, 'You allow this on lichess.org. It asks to read and write studies, nothing else.'),
    keeps(),
    h('section', { class: 'panel' }, h('h2', {}, 'Try it: this game says "Hello from Chess-DB"'),
      h('p', { class: 'hint' }, 'Before every move, all legal moves are sorted. Which one is played spells the next bits. Step through and watch the letters appear. Your own data is encrypted first, so its games say nothing to others.'), replay(games, 'hello', 128)),
  ];
}

const fairUse = () => ask({
  title: 'Please be kind to Lichess',
  body: [
    h('p', {}, 'This is a small fun project. Lichess is a free service that runs on donations, and it does not know or endorse this app. So everything here is small on purpose:'),
    h('ul', {}, h('li', {}, `${size(me.limits.file)} for one file, ${size(me.limits.bytes)} for a whole account`),
      h('li', {}, `${me.limits.games} games a day. Bigger files are sent over several days`)),
    h('p', {}, 'Trying to get around the limits, or using several accounts, is not tolerated and gets an account suspended.'),
  ],
  ok: 'I will be kind', cancel: 'Not now',
  act: () => api('POST', 'accept'),
}).then(ok => ok && refresh().then(route)).catch(oops);

// ---- Overview ----

const PARTS = [['SQL databases', 'databaseBytes', 'one'], ['Files', 'fileBytes', 'two'], ['Database history', 'historyBytes', 'three']];

function spaceBar(storages, total, caption) {
  const bytes = s => PARTS.map(([, key]) => s[key] + (key === 'fileBytes' ? s.waitingBytes : 0));
  const sums = PARTS.map((_, i) => storages.reduce((n, s) => n + bytes(s)[i], 0));
  const used = sums.reduce((a, b) => a + b, 0);
  const segment = (n, cls, text) => {
    const node = h('span', { class: cls, title: text });
    node.style.flexGrow = n;
    return n > 0 && node;
  };
  return h('div', { class: 'space' },
    h('p', {}, h('strong', {}, size(used)), ` ${caption}`),
    h('div', { class: 'bar', role: 'img', 'aria-label': PARTS.map(([name], i) => `${name} ${size(sums[i])}`).join(', ') },
      PARTS.map(([name, , cls], i) => segment(sums[i], cls, `${name}: ${size(sums[i])}`)), segment(Math.max(0, total - used), 'free', `Free: ${size(total - used)}`)),
    h('ul', { class: 'legend' }, PARTS.map(([name, , cls], i) => h('li', {}, h('i', { class: cls }), `${name} `, h('b', {}, size(sums[i]))))));
}

// The day's games as a chessboard: 64 squares are the whole allowance.
function dayBoard(used, limit) {
  const filled = used ? Math.max(1, Math.round(Math.min(1, used / limit) * 64)) : 0;
  return h('div', { class: 'dayboard', role: 'img', 'aria-label': `${used} of ${limit} games used` },
    Array.from({ length: 64 }, (_, i) => h('span', { class: `${(i + (i >> 3)) % 2 ? 'dark' : ''} ${i < filled ? 'used' : ''}` })));
}

function historyChart(days) {
  const byDay = new Map(days.map(d => [d.day, d.games]));
  const list = Array.from({ length: 14 }, (_, i) => new Date(Date.now() - (13 - i) * 864e5).toISOString().slice(0, 10));
  const top = Math.max(1, ...days.map(d => d.games));
  const label = day => new Date(day + 'T12:00Z').toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
  return h('div', {},
    h('div', { class: 'days' }, list.map(day => {
      const n = byDay.get(day) ?? 0;
      const fill = h('span', {});
      fill.style.height = `${n / top * 100}%`;
      return h('div', { tabindex: 0, 'aria-label': `${label(day)}: ${plural(n, 'game')}`, 'data-tip': `${label(day)}: ${plural(n, 'game')}` }, n === top && n > 0 && h('b', {}, n), n > 0 && fill);
    })),
    h('p', { class: 'axis' }, h('span', {}, label(list[0])), h('span', {}, 'today (UTC)')));
}

function jobCard(job, name) {
  const s = storage(job.storage);
  const change = (action, text) => h('button', { onclick: act(async () => {
    if (action === 'cancel' && !await ask({ title: 'Cancel this upload?', danger: true, ok: 'Cancel upload', cancel: 'Keep sending',
      body: h('p', {}, `${plural(job.sentGames, 'game')} already sent will be deleted from Lichess. They still count for today.`), act: () => {} })) return;
    await api('POST', `jobs/${job.id}/${action}`);
    await refresh();
    await route();
  }) }, text);
  const state = {
    sending: `Sending. About done ${when(job.estimatedDone)}`,
    checking: 'All games are sent. Reading them back once more',
    finishing: s?.open ? 'Checked. Adding it to the storage' : 'Everything is on Lichess. Open the storage to finish',
    paused: job.problem || 'Paused',
  }[job.state];
  return h('div', { class: 'job' },
    h('p', {}, h('strong', {}, name ?? `Big file in ${s?.name ?? 'a storage'}`), ` ${size(job.size)}`),
    h('progress', { max: 100, value: job.percent, 'aria-label': 'Sent' }),
    h('p', { class: 'hint' }, `${job.sentGames.toLocaleString()} of ${plural(job.games, 'game')}. ${state}. Not fully on Lichess yet, so it cannot be recovered elsewhere.`),
    job.problem && job.state !== 'paused' && h('p', { class: 'hint' }, job.problem),
    h('div', { class: 'row' }, job.state === 'paused' ? change('resume', 'Resume') : change('pause', 'Pause'), change('cancel', 'Cancel')));
}

function overview() {
  const { usage, limits } = me;
  return [
    h('header', { class: 'row between' }, h('h1', {}, 'Overview'), h('button', { class: 'primary', onclick: create }, 'New storage')),
    me.storages.length === 0
      ? h('section', { class: 'panel empty' }, h('h2', {}, 'No storages yet'),
        h('p', {}, 'A storage is a SQL database and a place for files, locked with its own key.'),
        h('div', { class: 'row' }, h('button', { class: 'primary', onclick: create }, 'Create the first one'),
          h('button', { onclick: () => openStorage() }, 'I have a key already')))
      : h('section', { class: 'cards' }, me.storages.map(card)),
    me.jobs.length > 0 && h('section', { class: 'panel' }, h('h2', {}, 'On the way to Lichess'), me.jobs.map(j => jobCard(j))),
    h('div', { class: 'split' },
      h('section', { class: 'panel today' }, h('h2', {}, 'Games in the last 24 hours'),
        h('div', { class: 'row top' }, dayBoard(usage.games, limits.games),
          h('div', {}, h('p', { class: 'figure' }, usage.games.toLocaleString(), h('small', {}, ` of ${limits.games}`)),
            h('p', { class: 'hint' }, 'The full board is your allowance. This is an estimate: only games sent by this app are counted.'),
            usage.nextFree && h('p', { class: 'hint' }, `The first ones free up ${when(usage.nextFree)}.`),
            h('p', { class: 'hint' }, `New studies: ${usage.studies} of ${limits.studies}.`),
            me.gamesToDelete > 0 && h('p', { class: 'hint' }, `${plural(me.gamesToDelete, 'game')} waiting to be deleted from Lichess.`)))),
      h('section', { class: 'panel' }, h('h2', {}, 'Games per day'), me.history.length ? historyChart(me.history) : h('p', { class: 'hint' }, 'Nothing sent yet.')),
      h('section', { class: 'panel' }, h('h2', {}, 'Space'),
        spaceBar(me.storages, limits.bytes, `of ${size(limits.bytes)} used`),
        me.storages.length > 1 && h('table', { class: 'plain' }, h('thead', {}, h('tr', {}, ['Storage', 'SQL', 'Files', 'History'].map(t => h('th', {}, t)))),
          h('tbody', {}, me.storages.map(s => h('tr', {}, h('td', {}, s.name), h('td', {}, size(s.databaseBytes)), h('td', {}, size(s.fileBytes + s.waitingBytes)), h('td', {}, size(s.historyBytes))))))),
      h('section', { class: 'panel' }, h('h2', {}, 'Recent activity'),
        me.activity.length ? h('ul', { class: 'activity' }, me.activity.map(e => h('li', {}, h('time', {}, when(e.at)), ` ${e.text}`, storage(e.storage) && h('small', {}, ` ${storage(e.storage).name}`))))
          : h('p', { class: 'hint' }, 'Nothing yet.'))),
  ];
}

const card = s => h('a', { class: 'card', href: `#/s/${s.id}` },
  h('span', { class: 'row between' }, h('strong', {}, s.name), h('small', { class: s.open ? 'tag on' : 'tag' }, s.open ? 'Open' : 'Locked')),
  h('span', {}, `${size(s.databaseBytes)} SQL, ${plural(s.files, 'file')}`),
  h('small', {}, `${plural(s.games, 'game')} on Lichess`));

// ---- Create, open, delete ----

const KEY_HINT = 'Lost keys cannot be recovered by anyone.';

async function create() {
  if (!me.accepted) return fairUse();
  const made = await ask({
    title: 'New storage', ok: 'Create', busy: 'Storing the first games',
    body: [field('Name', h('input', { name: 'name', required: true, maxlength: 60, autocomplete: 'off', autofocus: true }), 'Only you and this server see it.')],
    act: async form => ({ ...await json('POST', 'storages', { name: form.get('name') }), name: form.get('name') }),
  });
  if (!made) return;
  await refresh().catch(oops);
  await showSecret('Save the key of this storage', made.key, `${made.name} storage key.txt`,
    `This is the only time you see it. The storage locks when the server restarts, and only this key opens it again. ${KEY_HINT}`);
  go(`s/${made.id}`);
}

const showSecret = (title, secret, file, text) => ask({
  title, cancel: null, ok: 'Done',
  body: [
    h('p', {}, text),
    h('output', { class: 'secret', tabindex: 0 }, secret),
    h('div', { class: 'row' }, h('button', { type: 'button', onclick: () => copy(secret) }, 'Copy'),
      h('button', { type: 'button', onclick: () => save(new Blob([secret + '\n']), file) }, 'Download')),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', required: true }), 'I saved it in a safe place'),
  ],
  act: () => {},
});

async function openStorage(s) {
  const opened = await ask({
    title: s ? `Open ${s.name}` : 'Open a storage with its key', ok: 'Open', busy: 'Reading it from Lichess',
    body: [
      field('Storage key', h('input', { name: 'key', type: 'password', required: true, autocomplete: 'off', spellcheck: 'false', autofocus: true, placeholder: 'cdbkey_...' })),
      !s && h('p', { class: 'hint' }, 'This also brings back a storage that was made on another computer or server, as long as it is on this Lichess account. Do not write to it from two servers at once.'),
      h('p', { class: 'hint' }, 'It is read from Lichess, which takes a few seconds and costs no games.'),
    ],
    act: form => json('POST', 'open', { key: form.get('key').trim(), storage: s?.id ?? '' }),
  });
  if (!opened) return;
  await refresh().catch(oops);
  if (location.hash === `#/s/${opened.id}`) route(); else go(`s/${opened.id}`);
}

async function removeStorage(s) {
  const gone = await ask({
    title: `Delete ${s.name}?`, danger: true, ok: 'Delete storage', busy: 'Deleting',
    body: [
      h('p', {}, `Its database, history and ${plural(s.files, 'file')} are gone for good, and its ${plural(s.games, 'game')} are deleted from Lichess. Only games made by this app are touched.`),
      field(`Type ${s.name} to confirm`, h('input', { name: 'name', required: true, autocomplete: 'off', autofocus: true })),
    ],
    act: form => json('DELETE', `storages/${s.id}`, { name: form.get('name') }),
  });
  if (!gone) return;
  say(`Deleted. ${plural(gone.games, 'game')} will be removed from Lichess.`);
  await refresh().catch(oops);
  go('');
}

// ---- One storage ----

const TABS = [['', 'Summary'], ['sql', 'SQL'], ['files', 'Files'], ['games', 'Games'], ['history', 'History'], ['api', 'API']];

async function storagePage(s, tab, signal) {
  const head = h('header', {},
    h('div', { class: 'row between' }, h('h1', {}, s.name), s.open
      ? h('button', { onclick: act(async () => { await api('POST', at(s.id) + 'lock'); await refresh(); await route(); }) }, 'Lock')
      : h('button', { class: 'primary', onclick: () => openStorage(s) }, 'Open')),
    s.open && h('nav', { class: 'tabs', 'aria-label': 'Storage' }, TABS.map(([path, name]) =>
      h('a', { href: `#/s/${s.id}${path && '/' + path}`, 'aria-current': (tab.split('?')[0] === path) && 'page' }, name))),
    s.warning && h('p', { class: 'banner' }, s.warning));
  if (!s.open) {
    return [head, h('section', { class: 'panel empty' }, h('h2', {}, 'This storage is locked'),
      h('p', {}, 'Only its key opens it. The server does not have the key.'),
      h('div', { class: 'row' }, h('button', { class: 'primary', onclick: () => openStorage(s) }, 'Open with its key'), h('button', { class: 'danger', onclick: () => removeStorage(s) }, 'Delete')))];
  }
  const [name, detail] = tab.split('?');
  const views = { sql: sqlView, files: filesView, games: gamesView, history: historyView, api: apiView };
  return [head, await (views[name] ?? summaryView)(s, signal, detail)];
}

async function summaryView(s, signal) {
  const [info, { tables }] = await Promise.all([json('GET', `storages/${s.id}`, undefined, signal), json('GET', at(s.id) + 'tables', undefined, signal)]);
  const tile = (label, value) => h('div', {}, h('dt', {}, label), h('dd', {}, value));
  return [
    h('dl', { class: 'tiles' }, tile('Tables', tables.filter(t => t.type === 'table').length), tile('Files', info.files), tile('Games on Lichess', info.games.toLocaleString()),
      tile('Commits', info.commits), tile('API requests today', info.apiRequests)),
    h('section', { class: 'panel' }, h('h2', {}, 'Space'), spaceBar([info], me.limits.bytes - me.usage.bytes + info.databaseBytes + info.fileBytes + info.historyBytes + info.waitingBytes, 'in this storage. The light part is still free in your account')),
    h('section', { class: 'panel' }, h('h2', {}, 'Where it is'), h('p', {}, `Private studies on lichess.org, made ${when(info.created)}:`),
      h('ul', {}, info.studies?.map(url => h('li', {}, h('a', { href: url, target: '_blank', rel: 'noopener' }, url.replace(/^https?:\/\//, ''))))),
      h('p', { class: 'hint' }, 'You can look at them there. Do not edit or delete chapters, or the storage will not open.')),
    h('section', { class: 'panel' }, h('h2', {}, 'Delete this storage'), h('p', { class: 'hint' }, 'Export the database and download your files first.'),
      h('div', {}, h('button', { class: 'danger', onclick: () => removeStorage(s) }, 'Delete'))),
  ];
}

// ---- SQL ----

const EXAMPLE = `CREATE TABLE openings (id INTEGER PRIMARY KEY, name TEXT, eco TEXT);
INSERT INTO openings (name, eco) VALUES ('Sicilian Defence', 'B20'), ('Ruy Lopez', 'C60');
SELECT * FROM openings;`;
const quoted = name => `"${name.replaceAll('"', '""')}"`;

function cell(value) {
  if (value === null) return h('td', { class: 'null' }, 'NULL');
  if (typeof value === 'object') return h('td', { class: 'null' }, `BLOB, ${size(atob(value.base64).length)}`);
  const text = String(value);
  return h('td', { class: typeof value === 'number' && 'number', title: text.length > 200 && text.slice(0, 2000) }, text.length > 200 ? text.slice(0, 200) + '\u2026' : text);
}

function resultTable(result) {
  if (!result.columns.length) return h('p', { class: 'hint' }, `Done. ${plural(result.changes, 'row')} changed.`);
  const body = h('tbody');
  let shown = 0;
  const more = h('button', { onclick: () => add() });
  const add = () => { // in parts, so that a large result does not block the page
    body.append(...result.rows.slice(shown, shown += 200).map(row => h('tr', {}, row.map(cell))));
    more.hidden = shown >= result.rows.length;
    more.textContent = `Show more (${result.rows.length - shown} left)`;
  };
  add();
  return h('div', {}, h('div', { class: 'scroll', tabindex: 0, role: 'region', 'aria-label': 'Result' },
    h('table', {}, h('thead', {}, h('tr', {}, result.columns.map(c => h('th', { scope: 'col' }, c)))), body)),
    h('div', { class: 'row' }, h('span', { class: 'hint' }, plural(result.rows.length, 'row') + (result.truncated ? '. There are more, add a LIMIT and OFFSET' : '')), more));
}

async function sqlView(s, signal, commit) {
  const seq = Number(commit) || 0;
  const query = seq ? `?at=${seq}` : '';
  const editor = h('textarea', { rows: 8, spellcheck: 'false', 'aria-label': 'SQL', onkeydown: event => {
    if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) { event.preventDefault(); run(); }
  }, oninput: () => drafts.set(s.id, editor.value) });
  editor.value = drafts.get(s.id) ?? '';
  const output = h('section', { class: 'panel results', 'aria-live': 'polite' }, h('p', { class: 'hint' }, 'Results appear here. Reading costs no games.'));
  const list = h('div', { class: 'tables' });
  const button = h('button', { class: 'primary', onclick: () => run() }, 'Run');
  let hasTables = false;

  async function loadTables() {
    const { tables } = await json('GET', at(s.id) + 'tables' + query, undefined, signal);
    hasTables = tables.some(t => t.type === 'table');
    list.replaceChildren(...tables.map(t => h('details', {},
      h('summary', {}, h('strong', {}, t.name), h('small', {}, t.rows != null ? ` ${plural(t.rows, 'row')}` : ` ${t.type}`)),
      t.columns && h('ul', {}, t.columns.map(c => h('li', {}, c.name, h('small', {}, ` ${c.type}${c.key ? ' key' : ''}${c.notNull ? ' not null' : ''}`)))),
      h('div', { class: 'row' }, t.columns && h('button', { onclick: () => run(`SELECT * FROM ${quoted(t.name)} LIMIT 200;`) }, 'Browse'),
        h('button', { onclick: () => { editor.value = t.sql + ';'; drafts.set(s.id, editor.value); editor.focus(); } }, 'Show SQL')))));
    if (!tables.length) {
      list.append(h('p', { class: 'hint' }, 'No tables yet.'),
        ...seq ? [] : [h('button', { onclick: () => { editor.value = EXAMPLE; drafts.set(s.id, EXAMPLE); editor.focus(); } }, 'Insert an example')]);
    }
  }

  async function run(text) {
    if (text) { editor.value = text; drafts.set(s.id, text); }
    if (!editor.value.trim() || button.disabled) return;
    // What is selected runs alone.
    const sql = editor.value.slice(editor.selectionStart, editor.selectionEnd).trim() || editor.value;
    button.disabled = true;
    output.setAttribute('aria-busy', 'true');
    const slow = setTimeout(() => output.replaceChildren(h('p', {}, 'A write is on its way to Lichess, then it is read back to check it. This takes a few seconds.')), 700);
    try {
      const reply = await json('POST', at(s.id) + 'sql', { sql, at: seq }, signal);
      clearTimeout(slow);
      const note = reply.commit ? `Commit ${reply.commit}, stored in ${plural(reply.games, 'game')} and checked. ` : '';
      output.replaceChildren(h('p', { class: 'hint' }, `${note}${reply.ms < 1000 ? `${reply.ms.toFixed(1)} ms` : `${(reply.ms / 1000).toFixed(1)} s`}`), ...reply.results.map(resultTable));
      if (reply.commit) { await loadTables(); await refresh(); }
    } catch (err) {
      clearTimeout(slow);
      if (signal.aborted) return;
      output.replaceChildren(h('p', { class: 'error' }, err.message));
      if (err.status === 423) { await refresh(); route(); }
    } finally {
      button.disabled = false;
      output.removeAttribute('aria-busy');
    }
  }

  await loadTables();
  return [
    seq > 0 && h('div', { class: 'banner row between' }, `The database as it was after commit ${seq}. You can look, but not change it.`,
      h('span', { class: 'row' }, h('button', { onclick: () => restore(s, seq) }, 'Restore this'), h('a', { href: `#/s/${s.id}/sql` }, 'Back to now'))),
    h('div', { class: 'sql' },
      h('aside', { class: 'panel' }, h('h2', {}, 'Tables'), list,
        h('button', { onclick: e => download(at(s.id) + 'export' + query, s.name + (seq ? `-commit-${seq}` : '') + '.sqlite', e.currentTarget) }, 'Export as SQLite file')),
      h('div', { class: 'stack' }, h('section', { class: 'panel' }, editor,
        h('div', { class: 'row between' }, h('span', { class: 'hint' }, 'Ctrl+Enter runs it, or only the selected part. One run is one commit.'), button)), output)),
  ];
}

async function restore(s, seq) {
  const done = await ask({
    title: `Restore commit ${seq}?`, ok: 'Restore', busy: 'Storing it on Lichess',
    body: h('p', {}, 'The database becomes what it was then, as a new commit. Nothing in the history is erased, so you can go back again. Files do not change.'),
    act: () => json('POST', at(s.id) + 'restore', { commit: seq }),
  });
  if (!done) return;
  say(`Restored as commit ${done.commit}, in ${plural(done.games, 'game')}.`);
  await refresh().catch(oops);
  if (location.hash === `#/s/${s.id}/history`) route(); else go(`s/${s.id}/history`);
}

// ---- Files ----

async function filesView(s, signal, encoded = '') {
  const folder = decodeURIComponent(encoded);
  const { files } = await json('GET', `${at(s.id)}files?prefix=${encodeURIComponent(folder)}`, undefined, signal);
  const here = [], folders = new Map();
  for (const f of files) {
    const rest = f.name.slice(folder.length);
    const cut = rest.indexOf('/');
    if (cut < 0) here.push(f);
    else folders.set(rest.slice(0, cut + 1), (folders.get(rest.slice(0, cut + 1)) ?? 0) + 1);
  }
  const link = path => `#/s/${s.id}/files${path && '?' + encodeURIComponent(path)}`;
  const crumbs = folder.split('/').slice(0, -1);
  const input = h('input', { type: 'file', multiple: true, class: 'sr-only', id: 'pick', onchange: () => { upload(s, folder, [...input.files]); input.value = ''; } });
  const drop = h('section', { class: 'panel drop',
    ondragover: event => { event.preventDefault(); drop.classList.add('over'); },
    ondragleave: event => { if (!drop.contains(event.relatedTarget)) drop.classList.remove('over'); },
    ondrop: event => { event.preventDefault(); drop.classList.remove('over'); upload(s, folder, [...event.dataTransfer.files]); },
  },
    h('div', { class: 'row between' },
      h('nav', { class: 'crumbs', 'aria-label': 'Folder' }, h('a', { href: link('') }, s.name), crumbs.map((c, i) => [' / ', h('a', { href: link(crumbs.slice(0, i + 1).join('/') + '/') }, c)])),
      h('span', {}, input, h('label', { for: 'pick', class: 'button primary' }, 'Upload files'))),
    here.length + folders.size === 0 ? h('p', { class: 'empty' }, 'No files here. Drop some, or use the button.')
      : h('div', { class: 'scroll' }, h('table', { class: 'files' }, h('thead', {}, h('tr', {}, ['Name', 'Size', 'Games', 'Stored', ''].map(t => h('th', { scope: 'col' }, t)))),
        h('tbody', {}, [...folders].map(([name, n]) => h('tr', {}, h('td', {}, h('a', { href: link(folder + name) }, name)), h('td', {}), h('td', {}), h('td', {}), h('td', {}, h('small', {}, plural(n, 'file'))))),
          here.map(f => h('tr', {}, h('td', {}, f.name.slice(folder.length), f.uploading && h('small', { class: 'tag' }, 'uploading, not fully on Lichess yet')),
            h('td', {}, size(f.size)), h('td', {}, f.games.toLocaleString()), h('td', {}, when(f.time)),
            h('td', {}, h('div', { class: 'row' }, h('button', { 'aria-label': `Download ${f.name}`, onclick: e => download(filePath(s.id, f.name), f.name.split('/').at(-1), e.currentTarget) }, 'Download'),
              !f.uploading && h('button', { 'aria-label': `Delete ${f.name}`, onclick: () => removeFile(s, f) }, 'Delete')))))))),
    h('p', { class: 'hint' }, `Up to ${size(me.limits.file)} each. Please keep it small: Lichess is free and runs on donations.`));
  const waiting = files.filter(f => f.uploading);
  return [waiting.length > 0 && h('section', { class: 'panel' }, waiting.map(f => jobCard(f.uploading, f.name))), drop];
}

async function removeFile(s, f) {
  const gone = await ask({ title: 'Delete this file?', danger: true, ok: 'Delete file', busy: 'Deleting',
    body: h('p', {}, `${f.name} is gone for good. Its ${plural(f.games, 'game')} are deleted from Lichess, but still count for today.`),
    act: () => api('DELETE', filePath(s.id, f.name)) });
  if (!gone) return;
  say('Deleted.');
  await refresh().catch(oops);
  route();
}

async function upload(s, folder, files) {
  if (!files.length) return;
  if (!me.accepted) return fairUse();
  const large = files.filter(f => f.size > me.limits.file);
  if (large.length) return say(`${large.map(f => f.name).join(', ')}: larger than the limit of ${size(me.limits.file)}. This small project cannot take big files.`, true);
  say('Working out how many games this takes.');
  const plans = [];
  try {
    for (const file of files) {
      const path = filePath(s.id, folder + file.name);
      plans.push({ file, path, ...await json('PUT', path + '?dry=1', file) });
    }
  } catch (err) { return oops(err); }
  say('');
  const games = plans.reduce((n, p) => n + p.games, 0);
  const big = plans.filter(p => !p.direct);
  const progress = h('p', { role: 'status' });
  await ask({
    title: files.length === 1 ? `Upload ${files[0].name}?` : `Upload ${plural(files.length, 'file')}?`, ok: 'Upload', busy: 'Uploading',
    body: [
      h('table', { class: 'plain' }, h('thead', {}, h('tr', {}, ['File', 'Size', 'Compressed', 'Games'].map(t => h('th', {}, t)))),
        h('tbody', {}, plans.map(p => h('tr', {}, h('td', {}, p.file.name, p.replaces && h('small', {}, ' replaces the old one')), h('td', {}, size(p.size)), h('td', {}, size(p.compressed)), h('td', {}, p.games.toLocaleString()))))),
      h('p', {}, `${plural(games, 'game')}. ${plural(plans[0].left, 'game')} left in the next 24 hours.`),
      big.length > 0 && h('p', { class: 'banner' }, `${big.length === 1 ? big[0].file.name : plural(big.length, 'file')} is sent in daily parts and takes about ${plural(Math.max(...big.map(p => p.days)), 'day')}. You upload it once, then the server does the rest while it runs, also when the storage is locked. Until then it cannot be recovered from Lichess alone.`),
      big.length > 1 && h('p', { class: 'error' }, 'Only one big file can be on its way at a time, so the others will be refused.'),
      progress,
    ],
    act: async () => {
      while (plans.length) { // what is done is not sent again after an error
        const p = plans[0];
        progress.textContent = p.direct ? `${p.file.name}: sending to Lichess, then reading it back.` : `${p.file.name}: preparing.`;
        await api('PUT', p.path + '?queue=1', p.file);
        plans.shift();
      }
    },
  });
  await refresh().catch(oops);
  route();
}

// ---- Games ----

const KINDS = { c: 'Storage created', s: 'SQL', f: 'File stored', d: 'File deleted' };

const blockName = b => (b.what === 'f' && b.kind === 'log' ? 'File log entry' : KINDS[b.what] ?? 'Data') + (b.commit ? `, commit ${b.commit}` : '');

async function gamesView(s, signal, wanted) {
  const { blocks } = await json('GET', at(s.id) + 'blocks', undefined, signal);
  const viewer = h('section', { class: 'panel viewer' });
  const buttons = new Map();
  async function pick(b) {
    buttons.forEach((node, id) => node.setAttribute('aria-current', id === b.id));
    viewer.setAttribute('aria-busy', 'true');
    viewer.replaceChildren(h('p', { class: 'hint' }, 'Reading the games from Lichess.'));
    try {
      const { games } = await json('GET', at(s.id) + 'blocks/' + b.id, undefined, signal);
      if (buttons.get(b.id).getAttribute('aria-current') !== 'true') return;
      viewer.replaceChildren(h('div', { class: 'row between' }, h('h2', {}, blockName(b)),
        h('a', { href: b.study, target: '_blank', rel: 'noopener' }, 'Study on Lichess')),
        h('p', { class: 'hint' }, `${b.about}${b.about ? '. ' : ''}${games.length === 1 ? 'This game is' : `These ${games.length} games together are`} one encrypted block.`), replay(games, b.id));
    } catch (err) {
      if (!signal.aborted) viewer.replaceChildren(h('p', { class: 'error' }, err.message));
    } finally {
      viewer.removeAttribute('aria-busy');
    }
  }
  const list = h('ul', { class: 'blocks' }, blocks.map(b => {
    const button = h('button', { onclick: () => pick(b) }, h('strong', {}, blockName(b)),
      h('small', {}, `${plural(b.games, 'game')}${b.about ? ', ' + b.about : ''}`));
    buttons.set(b.id, button);
    return h('li', {}, button);
  }));
  const first = blocks.find(b => String(b.commit) === wanted) ?? blocks[0];
  if (first) pick(first);
  return h('div', { class: 'browse' }, h('aside', { class: 'panel' }, h('h2', {}, plural(blocks.reduce((n, b) => n + b.games, 0), 'game')), list), viewer);
}

// ---- History ----

async function historyView(s, signal) {
  const { commits } = await json('GET', at(s.id) + 'history', undefined, signal);
  const list = h('tbody');
  let shown = commits.length;
  const more = h('button', { onclick: () => add() }, 'Show older');
  const add = () => {
    const end = shown;
    shown = Math.max(0, shown - 100);
    list.append(...commits.slice(shown, end).reverse().map(c => h('tr', {},
      h('td', { class: 'number' }, c.commit), h('td', {}, when(c.time)), h('td', {}, c.restores ? 'Restore' : KINDS[c.kind]),
      h('td', { class: 'note' }, c.note), h('td', { class: 'number' }, c.games),
      h('td', {}, h('div', { class: 'row' }, h('a', { href: `#/s/${s.id}/games?${c.commit}` }, 'Games'),
        (c.kind === 's') && h('a', { href: `#/s/${s.id}/sql?${c.commit}` }, 'Look'),
        (c.kind === 's' || c.kind === 'c') && c.commit < commits.length && h('button', { onclick: () => restore(s, c.commit) }, 'Restore'))))));
    more.hidden = shown === 0;
  };
  add();
  return h('section', { class: 'panel' }, h('h2', {}, 'Every change, newest first'),
    h('p', { class: 'hint' }, `The history goes back to ${when(commits[0].time)}, when the storage was made. Each change of the database can be looked at and restored. Files are not part of that: a deleted file is gone.`),
    h('div', { class: 'scroll' }, h('table', {}, h('thead', {}, h('tr', {}, ['Commit', 'Time', 'What', 'Note', 'Games', ''].map(t => h('th', { scope: 'col' }, t)))), list)), more);
}

// ---- API ----

function apiView(s) {
  const base = location.origin + '/api/v1';
  const examples = {
    curl: `curl ${base}/sql \\
  -H "Authorization: Bearer $CHESSDB_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"sql": "SELECT * FROM openings WHERE eco = ?", "params": ["B20"]}'

curl ${base}/files/notes/hello.txt -T hello.txt \\
  -H "Authorization: Bearer $CHESSDB_API_KEY"`,
    JavaScript: `import { Client } from './chessdb.mjs'; // from the folder sdk/js

const db = new Client('${location.origin}', process.env.CHESSDB_API_KEY);
const { results } = await db.sql('SELECT * FROM openings WHERE eco = ?', ['B20']);
await db.put('notes/hello.txt', 'Hello', 'text/plain');
console.log(results[0].rows, await db.files('notes/'));`,
    Python: `import os
from chessdb import Client  # from the folder sdk/python

db = Client("${location.origin}", os.environ["CHESSDB_API_KEY"])
rows = db.sql("SELECT * FROM openings WHERE eco = ?", ["B20"])["results"][0]["rows"]
db.put("notes/hello.txt", b"Hello", "text/plain")
print(rows, db.files("notes/"))`,
    Go: `import chessdb "github.com/SayanNnd/Chess-DB/sdk/go"

db := chessdb.New("${location.origin}", os.Getenv("CHESSDB_API_KEY"))
reply, err := db.SQL(ctx, "SELECT * FROM openings WHERE eco = ?", "B20")
err = db.Put(ctx, "notes/hello.txt", "text/plain", []byte("Hello"))`,
  };
  const code = h('pre', { tabindex: 0 });
  const show = name => { code.textContent = examples[name]; tabs.forEach(b => b.setAttribute('aria-pressed', b.textContent === name)); };
  const tabs = Object.keys(examples).map(name => h('button', { onclick: () => show(name) }, name));
  show('curl');
  const make = act(async () => {
    if (s.apiKey && !await ask({ title: 'Replace the API key?', danger: true, ok: 'Replace', body: h('p', {}, 'Programs that use the current key stop working at once.'), act: () => {} })) return;
    const { key } = await json('POST', at(s.id) + 'apikey');
    await showSecret('Save the API key', key, `${s.name} API key.txt`, 'This is the only time you see it. It reads and changes the database and files of this storage, and nothing else.');
    await refresh();
    route();
  });
  const revoke = act(async () => {
    if (!await ask({ title: 'Revoke the API key?', danger: true, ok: 'Revoke', body: h('p', {}, 'Programs that use it stop working at once.'), act: () => api('DELETE', at(s.id) + 'apikey') })) return;
    await refresh();
    route();
  });
  const calls = [['POST /sql', 'Run SQL: {"sql", "params"}'], ['GET /tables', 'Tables, columns and row counts'], ['GET /export', 'The database as a SQLite file'],
    ['GET /files?prefix=', 'List files'], ['PUT /files/NAME', `Store a file. Above ${size(me.limits.direct)} compressed, add ?queue=1`], ['GET /files/NAME', 'Read a file'], ['DELETE /files/NAME', 'Delete a file']];
  return [
    h('section', { class: 'panel' }, h('h2', {}, 'API key'),
      h('p', {}, s.apiKey ? 'This storage has a key. It is kept only as a hash, so it cannot be shown again.' : 'No key yet. With one, your programs can use this storage while it is open.'),
      h('div', { class: 'row' }, h('button', { class: s.apiKey ? '' : 'primary', onclick: make }, s.apiKey ? 'Replace it' : 'Create a key'), s.apiKey && h('button', { class: 'danger', onclick: revoke }, 'Revoke')),
      h('p', { class: 'hint' }, `${plural(s.apiRequests, 'request')} today, at most ${me.limits.requests} a minute. A locked storage answers with status 423. Keep the key out of web pages and repositories.`)),
    h('section', { class: 'panel' }, h('h2', {}, 'Examples'), h('div', { class: 'row pick' }, tabs), code, h('div', {}, h('button', { onclick: () => copy(code.textContent) }, 'Copy'))),
    h('section', { class: 'panel' }, h('h2', {}, 'Calls'), h('p', { class: 'hint' }, `All start with ${base}`),
      h('div', { class: 'scroll' }, h('table', { class: 'plain' }, h('tbody', {}, calls.map(([call, text]) => h('tr', {}, h('td', {}, h('code', {}, call)), h('td', {}, text))))))),
  ];
}

// ---- Old values ----

async function oldPage(signal) {
  const { values } = await json('GET', 'old', undefined, signal);
  const viewer = h('section', { class: 'panel viewer', hidden: true });
  const look = v => act(async () => {
    const { games } = await json('GET', `old/${v.id}/games`, undefined, signal);
    viewer.hidden = false;
    viewer.replaceChildren(h('h2', {}, v.key), replay(games, v.key.replaceAll(':', '_')));
  });
  return [h('h1', {}, 'Old values'), h('p', {}, 'Stored before there were storages. They are not encrypted, and can only be read here.'),
    h('section', { class: 'panel scroll' }, h('table', {}, h('thead', {}, h('tr', {}, ['Key', 'Type', 'Size', 'Games', ''].map(t => h('th', { scope: 'col' }, t)))),
      h('tbody', {}, values.map(v => h('tr', {}, h('td', {}, v.key), h('td', {}, v.type), h('td', {}, size(v.size)), h('td', {}, v.games),
        h('td', {}, h('div', { class: 'row' }, h('button', { onclick: e => download(`old/${v.id}`, v.key.replaceAll(':', '_'), e.currentTarget) }, 'Download'), h('button', { onclick: look(v) }, 'Games'),
          h('a', { href: v.study, target: '_blank', rel: 'noopener' }, 'Study')))))))), viewer];
}

// ---- Account ----

function accountPage() {
  const { limits, usage } = me;
  const budget = h('input', { type: 'number', name: 'games', min: 63, max: limits.maxBigGames, value: limits.bigGames, required: true });
  const rows = [['One file', size(limits.file)], ['Whole account', `${size(limits.bytes)}, ${size(usage.bytes)} used`], ['Games in 24 hours', `${limits.games}, ${usage.games} used`],
    ['Games in 24 hours, all users of this server', `${limits.serverGames.toLocaleString()}, ${usage.serverGames.toLocaleString()} used`], ['Storages', `${limits.storages}, ${limits.openStorages} open at once`],
    ['One database', size(limits.database)], ['API requests', `${limits.requests} a minute`]];
  const leave = act(async () => { await api('POST', 'logout'); await refresh(); location.hash = ''; route(); });
  return [h('h1', {}, 'Account and limits'),
    h('section', { class: 'panel' }, h('h2', {}, me.user), h('p', {}, me.hosted ? 'Signed in with Lichess. Signing out locks your storages.' : 'Connected to Lichess. Disconnecting locks your storages and gives the permission back.'),
      h('div', { class: 'row' }, h('button', { onclick: leave }, me.hosted ? 'Sign out' : 'Disconnect'))),
    h('section', { class: 'panel' }, h('h2', {}, 'Limits'), h('p', { class: 'hint' }, 'Small on purpose. Lichess is a free service that runs on donations, and this project should stay a light guest there.'),
      h('table', { class: 'plain' }, h('tbody', {}, rows.map(([k, v]) => h('tr', {}, h('td', {}, k), h('td', {}, v)))))),
    h('section', { class: 'panel' }, h('h2', {}, 'Big files'),
      h('form', { class: 'row bottom', onsubmit: act(async event => { event.preventDefault(); await api('PUT', 'budget', { games: budget.valueAsNumber }); say('Saved.'); await refresh(); }) },
        field('Games a day they may use', budget, `Up to ${limits.maxBigGames}. The rest of your ${limits.games} stays free for normal writes.`), h('button', {}, 'Save'))),
    keeps(),
    h('section', { class: 'panel' }, h('h2', {}, 'Delete the account'),
      h('p', {}, 'Removes everything this server knows about you, except how many games you sent, which the limits need for some weeks. Games in your Lichess studies stay, and your storage keys still open them on another server. To remove the games too, delete the storages first and wait until they are gone.'),
      h('div', {}, h('button', { class: 'danger', onclick: async () => {
        if (!await ask({ title: 'Delete your account here?', danger: true, ok: 'Delete account', busy: 'Deleting',
          body: [me.jobs.length > 0 && h('p', { class: 'error' }, 'A big file is still being sent. It will be lost.'),
            me.gamesToDelete > 0 && h('p', { class: 'error' }, `${plural(me.gamesToDelete, 'game')} are still waiting to be deleted from Lichess, and would stay there.`),
            field(`Type ${me.user} to confirm`, h('input', { name: 'name', required: true, autocomplete: 'off', autofocus: true }))],
          act: form => api('DELETE', 'account', { name: form.get('name') }) })) return;
        await refresh().catch(oops);
        location.hash = '';
        route();
      } }, 'Delete account')))];
}

// ---- Start ----

addEventListener('hashchange', () => route().then(() => { main.focus({ preventScroll: true }); scrollTo(0, 0); }));
// Keeps counts and big files current, without disturbing what is typed.
setInterval(async () => {
  if (document.hidden || !me.connected) return;
  const before = JSON.stringify(me);
  await refresh().catch(() => {});
  if (JSON.stringify(me) !== before && !location.hash.slice(2) && !document.querySelector('dialog')) route();
}, 15_000);

try {
  await refresh();
  await route();
  if (me.connected && !me.accepted) fairUse();
} catch (err) {
  main.replaceChildren(h('h1', {}, 'Chess-DB'), h('p', { class: 'error' }, err.message), h('div', {}, h('button', { onclick: () => location.reload() }, 'Try again')));
}
