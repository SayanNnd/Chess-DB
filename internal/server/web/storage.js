// The pages of one storage.
import { api, ask, badge, button, busy, callout, copyButton, download, empty, field, h, icon, json, linkButton, oops, panel, plural, prefs, save, send, size, tabs, time, toast, when } from './dom.js';
import { replay } from './board.js';
import { codeBlock, highlight, sqlEditor } from './code.js';
import { app, at, fairUse, go, heading, jobCard, keyInput, keyPanel, lockStorage, onchange, openWith, page, refresh, reload, removeStorage, space, status, storage } from './core.js';

const drafts = new Map(); // SQL text by storage, in memory only
const filePath = (id, name) => at(id) + 'files/' + name.split('/').map(encodeURIComponent).join('/');
const quoted = name => `"${name.replaceAll('"', '""')}"`;
const KINDS = { c: ['Created', 'plus'], s: ['SQL', 'square-terminal'], f: ['File stored', 'file'], d: ['File deleted', 'trash-2'] };
const kind = c => c.restores ? ['Restore', 'rotate-ccw'] : KINDS[c.kind];

// ---- Locked ----

export function locked(s) {
  const input = keyInput();
  input.autofocus = true;
  const error = h('p', { class: 'error', role: 'alert' });
  const submit = h('button', { class: 'btn primary' }, 'Open storage');
  return h('section', { class: 'panel locked' }, h('form', { onsubmit: event => {
    event.preventDefault();
    error.textContent = '';
    busy(submit, async () => {
      submit.textContent = 'Reading it from Lichess';
      try { await openWith(input.value, s); await reload(); } catch (err) { error.textContent = err.message; submit.textContent = 'Open storage'; input.focus(); }
    });
  } }, h('span', { class: 'disc' }, icon('lock')), h('h2', {}, `${s.name} is locked`),
    h('p', { class: 'muted' }, 'Enter its storage key to see and change the data here. The server does not know the key. Reading the storage from Lichess takes a few seconds and costs no games.'),
    field('Storage key', input), error, submit,
    s.apiKey && h('small', {}, 'Programs with its API key work without this.')));
}

// ---- Dashboard ----

export async function dashboard(s, signal) {
  const [info, tables, commits] = await Promise.all([json('GET', `storages/${s.id}`, undefined, signal),
    s.open && json('GET', at(s.id) + 'tables', undefined, signal).then(r => r.tables), s.open && loadHistory(s, signal)]);
  const stat = (label, value, href) => h('div', {}, h('dt', {}, label), h('dd', {}, href ? h('a', { href }, value) : value));
  const { limits, usage } = app.me;
  const own = info.databaseBytes + info.fileBytes + info.historyBytes + info.waitingBytes;
  const jobs = app.me.jobs.filter(j => j.storage === s.id);
  return [
    heading(s.name, { badge: status(s), text: h('span', {}, 'Created ', time(info.created)), actions: s.open && [
      button('Lock', { icon: 'lock', onclick: () => lockStorage(s) }), linkButton('Connect', page(s.id, 'connect'), { icon: 'plug' }), linkButton('SQL editor', page(s.id, 'sql'), { icon: 'square-terminal', cls: 'primary' })] }),
    info.warning && callout(info.warning, 'warn'),
    !s.open && locked(s),
    h('dl', { class: 'stats' }, s.open && stat('Tables', tables.filter(t => t.type === 'table').length, page(s.id, 'tables')), stat('Files', info.files.toLocaleString(), page(s.id, 'files')),
      stat('Games on Lichess', info.games.toLocaleString(), page(s.id, 'games')), stat('Commits', info.commits.toLocaleString(), page(s.id, 'history')), stat('API requests today', info.apiRequests.toLocaleString(), page(s.id, 'connect'))),
    jobs.length > 0 && panel('On the way to Lichess', {}, jobs.map(j => jobCard(j))),
    h('div', { class: 'split' },
      commits && panel('Latest changes', { aside: h('a', { class: 'link', href: page(s.id, 'history') }, 'All of them'), body: false }, h('ul', { class: 'activity' }, commits.slice(-6).reverse().map(c => {
        const [name, iconName] = kind(c);
        return h('li', {}, icon(iconName), h('span', { class: 'grow' }, h('a', { class: 'name', href: page(s.id, `games?${c.commit}`) }, `${name}${c.note ? `: ${c.note}` : ''}`), h('small', {}, ` ${plural(c.games, 'game')}`)), h('small', {}, time(c.time)));
      }))),
      h('div', { class: 'stack' },
        panel('Space', { note: `${size(own)} in this storage` }, space([info], limits.bytes - usage.bytes + own)),
        panel('On Lichess', {}, h('p', { class: 'muted' }, 'The games are in these private studies. You can look at them there, but do not edit or delete chapters, or the storage cannot be read.'),
          h('ul', { class: 'studies' }, info.studies?.map(url => h('li', {}, h('a', { href: url, target: '_blank', rel: 'noopener' }, icon('external-link'), url.replace(/^https?:\/\//, '')))))))),
  ];
}

// ---- SQL ----

const EXAMPLE = `CREATE TABLE openings (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  eco TEXT
);

INSERT INTO openings (name, eco) VALUES
  ('Sicilian Defence', 'B20'),
  ('Ruy Lopez', 'C60');

SELECT * FROM openings;`;

function cell(value) {
  if (value === null) return h('td', { class: 'null' }, 'NULL');
  if (typeof value === 'object') return h('td', { class: 'null' }, `BLOB, ${size(atob(value.base64).length)}`);
  const text = String(value);
  return h('td', { class: typeof value === 'number' ? 'r num' : '', title: text.length > 60 ? text.slice(0, 2000) : null }, text.length > 200 ? text.slice(0, 200) + '\u2026' : text);
}

const grid = (columns, rows, first = 1) => h('table', { class: 'rows grid' }, h('thead', {}, h('tr', {}, h('th', { class: 'line' }, h('span', { class: 'sr-only' }, 'Row')),
  columns.map((c, i) => h('th', { scope: 'col', class: typeof rows[0]?.[i] === 'number' ? 'r' : '' }, c)), h('td'))),
h('tbody', {}, rows.map((row, i) => h('tr', {}, h('td', { class: 'line' }, first + i), row.map(cell), h('td')))));

// pager shows rows a page at a time, so that a large result does not block the page.
function resultTable(result) {
  if (!result.columns.length) return h('p', { class: 'done' }, icon('circle-check'), `Done. ${plural(result.changes, 'row')} changed.`);
  const box = h('div', { class: 'scroll sticky', tabindex: 0, role: 'region', 'aria-label': 'Rows' });
  const bar = h('div', { class: 'row between pager' });
  const show = from => {
    box.replaceChildren(result.rows.length ? grid(result.columns, result.rows.slice(from, from + prefs.rows), from + 1) : h('p', { class: 'done' }, 'No rows.'));
    box.scrollTop = 0;
    bar.replaceChildren(h('small', {}, plural(result.rows.length, 'row') + (result.truncated ? ', and there are more. Add LIMIT and OFFSET' : '')),
      ...result.rows.length > prefs.rows ? [pages(from, result.rows.length, show)] : []);
  };
  show(0);
  return h('div', { class: 'result' }, box, bar);
}

// A view does not say how many rows it has: `open` means that there may be more.
const pages = (from, total, show, open) => h('div', { class: 'row' }, h('small', {}, `${(from + 1).toLocaleString()} to ${Math.min(total, from + prefs.rows).toLocaleString()}${open ? '' : ` of ${total.toLocaleString()}`}`),
  button('', { icon: 'chevron-left', label: 'Previous rows', disabled: from === 0, onclick: () => show(from - prefs.rows) }),
  button('', { icon: 'chevron-right', label: 'Next rows', disabled: from + prefs.rows >= total, onclick: () => show(from + prefs.rows) }));

const travel = (s, seq, to) => seq > 0 && h('div', { class: 'callout accent' }, icon('history'), h('div', {}, h('strong', {}, `The database after commit ${seq}.`), ' You can look at everything, but not change it.'),
  h('div', { class: 'row' }, button('Restore this', { icon: 'rotate-ccw', onclick: () => restore(s, seq) }), linkButton('Back to now', page(s.id, to))));

export async function sqlPage(s, signal, commit) {
  const seq = Number(commit) || 0, query = seq ? `?at=${seq}` : '';
  const editor = sqlEditor({ value: drafts.get(s.id) ?? '', onrun: () => run(), oninput: text => drafts.set(s.id, text) });
  const output = h('section', { class: 'panel results', 'aria-live': 'polite', 'aria-label': 'Result' }, empty('table-2', 'No result yet', 'Run a query to see its rows here. Reading costs no games.'));
  const list = h('div', { class: 'schema' });
  const runButton = button('Run', { icon: 'play', cls: 'primary', onclick: () => run() });

  let schemaVersion = 0;
  async function loadTables() {
    const version = ++schemaVersion;
    const { tables } = await json('GET', at(s.id) + 'tables' + query, undefined, signal);
    if (version !== schemaVersion || signal.aborted) return;
    list.replaceChildren(...tables.map(t => h('details', {},
      h('summary', {}, icon('chevron-right'), h('span', { class: 'grow' }, t.name), h('small', {}, t.rows != null ? t.rows.toLocaleString() : t.type)),
      t.columns && h('ul', {}, t.columns.map(c => h('li', {}, h('span', {}, c.name, c.key && icon('key-round')), h('small', {}, c.type || 'any')))),
      h('div', { class: 'row' }, t.columns && h('button', { class: 'link', type: 'button', onclick: () => run(`SELECT * FROM ${quoted(t.name)} LIMIT 100;`) }, 'Select rows'),
        t.sql && h('button', { class: 'link', type: 'button', onclick: () => { editor.set(t.sql + ';'); editor.area.focus(); } }, 'Show SQL')))));
    if (!tables.length) {
      list.append(h('div', { class: 'none' }, h('p', { class: 'muted' }, 'No tables yet.'), !seq && button('Insert an example', { onclick: () => { editor.set(EXAMPLE); editor.area.focus(); } })));
    }
  }

  let running = false;
  async function run(text) {
    if (running) return;
    if (text) editor.set(text);
    const sql = editor.selected().trim() || editor.area.value; // what is selected runs alone
    if (!sql.trim()) return editor.area.focus();
    running = true;
    output.setAttribute('aria-busy', 'true');
    const slow = setTimeout(() => output.replaceChildren(empty('refresh-cw', 'Writing to Lichess', 'The change is sent as games and read back to check it. This takes a few seconds.')), 600);
    try {
      const reply = await json('POST', at(s.id) + 'sql', { sql, at: seq }, signal);
      clearTimeout(slow);
      output.replaceChildren(h('div', { class: 'ran' }, badge('Done', 'good', 'check'), h('span', { class: 'num' }, reply.ms < .1 ? 'under 0.1 ms' : reply.ms < 1000 ? `${reply.ms.toFixed(1)} ms` : `${(reply.ms / 1000).toFixed(1)} s`),
        reply.commit && h('span', {}, h('a', { class: 'link', href: page(s.id, `games?${reply.commit}`) }, `Commit ${reply.commit}`), `, stored in ${plural(reply.games, 'game')}`)),
      ...reply.results.map(resultTable));
      if (reply.commit) { await loadTables(); await refresh(); }
    } catch (err) {
      clearTimeout(slow);
      if (signal.aborted) return;
      if (err.status === 423) return reload();
      output.replaceChildren(h('div', { class: 'body' }, callout(h('pre', { class: 'wrap' }, err.message), 'bad')));
    } finally {
      running = false;
      output.removeAttribute('aria-busy');
    }
  }

  list.append(h('p', { class: 'muted', role: 'status' }, 'Loading tables…'));
  loadTables().catch(err => {
    if (signal.aborted || schemaVersion !== 1) return;
    if (err.status === 401 || err.status === 423) return reload().catch(oops);
    list.replaceChildren(callout(err.message, 'bad'));
  });
  return [
    h('h1', { class: 'sr-only' }, 'SQL editor'),
    travel(s, seq, 'sql'),
    h('div', { class: 'workbench' },
      h('aside', { class: 'panel' }, h('header', {}, h('h2', {}, 'Tables'),
        button('', { icon: 'download', cls: 'ghost', label: 'Export the database as a SQLite file', onclick: () => download(at(s.id) + 'export' + query, `${s.name}${seq ? `-commit-${seq}` : ''}.sqlite`) })), list),
      h('div', { class: 'stack' }, h('section', { class: 'panel writer' }, editor.node,
        h('footer', { class: 'row between' }, h('small', {}, h('kbd', {}, 'Ctrl'), ' ', h('kbd', {}, 'Enter'), ' runs everything, or only what is selected. One run is one commit.'), runButton)), output)),
  ];
}

export async function restore(s, seq) {
  const done = await ask({
    title: `Restore commit ${seq}?`, ok: 'Restore', working: 'Storing it on Lichess',
    body: h('p', {}, 'The database becomes what it was then, as a new commit. Nothing in the history is erased, so you can go back again. Files do not change.'),
    act: () => json('POST', at(s.id) + 'restore', { commit: seq }),
  });
  if (!done) return;
  toast(`Restored as commit ${done.commit}, in ${plural(done.games, 'game')}.`);
  await refresh();
  go(page(s.id, 'history'));
}

// ---- Tables ----

export async function tablesPage(s, signal, wanted) {
  const { tables } = await json('GET', at(s.id) + 'tables', undefined, signal);
  const all = tables.filter(t => t.columns);
  if (!all.length) {
    return [heading('Tables'), h('section', { class: 'panel' }, empty('table-2', 'No tables yet', 'Create one with SQL. The editor has an example to start with.', linkButton('Open the SQL editor', page(s.id, 'sql'), { icon: 'square-terminal', cls: 'primary' })))];
  }
  const table = all.find(t => t.name === decodeURIComponent(wanted ?? '')) ?? all[0];
  const view = h('div');
  const select = async from => {
    const reply = await json('POST', at(s.id) + 'sql', { sql: `SELECT * FROM ${quoted(table.name)} LIMIT ${prefs.rows} OFFSET ${from}` }, signal);
    const [result] = reply.results;
    view.replaceChildren(result.rows.length ? h('div', { class: 'scroll sticky tall', tabindex: 0, role: 'region', 'aria-label': `Rows of ${table.name}` }, grid(result.columns, result.rows, from + 1))
      : empty('table-2', 'No rows', 'This table is empty.'),
    h('div', { class: 'row between pager' }, h('small', { class: 'num' }, `${reply.ms.toFixed(1)} ms`), (result.rows.length === prefs.rows || from > 0) && pages(from, table.rows ?? from + result.rows.length + (result.rows.length === prefs.rows ? 1 : 0), select, table.rows == null)));
  };
  const structure = () => view.replaceChildren(h('div', { class: 'scroll' }, h('table', {}, h('thead', {}, h('tr', {}, ['Column', 'Type', 'Rules'].map(t => h('th', { scope: 'col' }, t)))),
    h('tbody', {}, table.columns.map(c => h('tr', {}, h('td', { class: 'name' }, c.name), h('td', { class: 'num' }, c.type || 'any'), h('td', {}, h('div', { class: 'row' }, c.key && badge('Primary key', 'accent', 'key-round'), c.notNull && badge('Not null')))))))),
  h('div', { class: 'body' }, h('pre', { class: 'sql' }, highlight(table.sql ?? '', 'sql'))));
  const picker = h('select', { class: 'select narrow-only', 'aria-label': 'Table', onchange: () => { location.hash = page(s.id, `tables?${encodeURIComponent(picker.value)}`); } }, all.map(t => h('option', { selected: t === table }, t.name)));
  const view2 = tabs('View', [['rows', 'Rows'], ['structure', 'Structure']], 'rows', key => { if (key === 'rows') select(0).catch(oops); else structure(); });
  return [
    heading('Tables', { actions: [
      linkButton('View moves', page(s.id, 'games?table=' + encodeURIComponent(table.name)), { icon: 'chess-knight' }),
      linkButton('New query', page(s.id, 'sql'), { icon: 'square-terminal' })] }),
    picker,
    h('div', { class: 'workbench' },
      h('aside', { class: 'panel wide-only' }, h('header', {}, h('h2', {}, plural(all.length, 'table'))), h('nav', { class: 'picks', 'aria-label': 'Tables' }, all.map(t =>
        h('a', { href: page(s.id, `tables?${encodeURIComponent(t.name)}`), 'aria-current': t === table && 'page' }, icon(t.type === 'view' ? 'eye' : 'table-2'), h('span', { class: 'grow' }, t.name), h('small', {}, t.rows?.toLocaleString() ?? t.type))))),
      h('section', { class: 'panel' }, h('header', { class: 'has-tabs' }, h('h2', { class: 'name' }, table.name), view2), view)),
  ];
}

// ---- Files ----

const mediaExtensions = new Map([['png', 'image/png'], ['jpg', 'image/jpeg'], ['jpeg', 'image/jpeg'], ['webp', 'image/webp'],
  ['gif', 'image/gif'], ['avif', 'image/avif'], ['bmp', 'image/bmp'], ['mp4', 'video/mp4'], ['webm', 'video/webm'],
  ['mov', 'video/quicktime'], ['ogv', 'video/ogg']]);
function mediaType(f) {
  const type = f.type.split(';')[0].trim().toLowerCase();
  if (/^(image\/(png|jpeg|gif|webp|avif|bmp)|video\/(mp4|webm|ogg|quicktime))$/.test(type)) return type;
  if (!type || type === 'application/octet-stream') {
    return mediaExtensions.get(f.name.split('.').at(-1).toLowerCase());
  }
}

async function previewFile(s, f, type, signal) {
  const blob = await (await api('GET', filePath(s.id, f.name), undefined, signal)).blob();
  if (signal.aborted) return;
  const url = URL.createObjectURL(blob.slice(0, blob.size, type));
  const name = f.name.split('/').at(-1);
  const media = type.startsWith('image/') ? h('img', { alt: name }) : h('video', { controls: true, playsinline: true });
  media.className = 'preview';
  const body = h('div', {}, media);
  media.onerror = () => body.replaceChildren(callout('This browser cannot preview the file. You can still download it.', 'warn'));
  media.src = url;
  const close = () => body.closest('dialog')?.close();
  signal.addEventListener('abort', close);
  try {
    await ask({ title: name, wide: true, body, cancel: 'Close', ok: 'Download', act: () => save(blob, name) });
  } finally {
    signal.removeEventListener('abort', close);
    URL.revokeObjectURL(url);
  }
}

export async function filesPage(s, signal, encoded = '') {
  const folder = decodeURIComponent(encoded);
  const { files } = await json('GET', `${at(s.id)}files?prefix=${encodeURIComponent(folder)}`, undefined, signal);
  const here = [], folders = new Map();
  for (const f of files) {
    const rest = f.name.slice(folder.length), cut = rest.indexOf('/');
    if (cut < 0) here.push(f);
    else folders.set(rest.slice(0, cut + 1), (folders.get(rest.slice(0, cut + 1)) ?? 0) + 1);
  }
  const link = path => page(s.id, `files${path && '?' + encodeURIComponent(path)}`);
  const crumbs = folder.split('/').slice(0, -1);
  const input = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { upload(s, folder, [...input.files]).catch(oops); input.value = ''; } });
  const pick = () => input.click();
  const drop = h('section', { class: 'panel drop',
    ondragover: event => { event.preventDefault(); drop.classList.add('over'); },
    ondragleave: event => { if (!drop.contains(event.relatedTarget)) drop.classList.remove('over'); },
    ondrop: event => { event.preventDefault(); drop.classList.remove('over'); upload(s, folder, [...event.dataTransfer.files]).catch(oops); },
  }, h('header', {}, h('nav', { class: 'path', 'aria-label': 'Folder' }, h('a', { href: link('') }, icon('folder'), 'All files'),
    crumbs.map((c, i) => [icon('chevron-right'), h('a', { href: link(crumbs.slice(0, i + 1).join('/') + '/') }, c)])), h('small', {}, plural(files.length, 'file'))),
  here.length + folders.size === 0
    ? empty('upload', 'Drop files here', `Up to ${size(app.me.limits.file)} each. They are compressed, encrypted and stored as games.`, button('Choose files', { cls: 'primary', onclick: pick }))
    : h('div', { class: 'scroll' }, h('table', { class: 'rows files' }, h('thead', {}, h('tr', {}, h('th', {}, 'Name'), h('th', { class: 'r' }, 'Size'), h('th', { class: 'r wide-only' }, 'Games'), h('th', { class: 'wide-only' }, 'Stored'), h('th', {}, h('span', { class: 'sr-only' }, 'Actions')))),
      h('tbody', {}, [...folders].map(([name, n]) => h('tr', {}, h('td', {}, h('a', { class: 'file', href: link(folder + name) }, icon('folder'), h('span', { class: 'name' }, name))), h('td', { class: 'r muted' }, plural(n, 'file')), h('td', { class: 'wide-only' }), h('td', { class: 'wide-only' }), h('td', {}))),
        here.map(f => {
          const short = f.name.slice(folder.length);
          const get = () => download(filePath(s.id, f.name), f.name.split('/').at(-1));
          const type = mediaType(f);
          const name = type ? h('button', { type: 'button', class: 'name', 'aria-label': 'Preview ' + f.name,
            onclick: event => busy(event.currentTarget, () => previewFile(s, f, type, signal)) }, short) : h('span', { class: 'name' }, short);
          return h('tr', {}, h('td', {}, h('span', { class: 'file' }, icon('file'), name, f.uploading && badge('Uploading', 'accent'))),
            h('td', { class: 'r num' }, size(f.size)), h('td', { class: 'r num wide-only' }, f.games.toLocaleString()), h('td', { class: 'muted wide-only' }, time(f.time)),
            h('td', { class: 'r' }, h('div', { class: 'row end nowrap' },
              !f.uploading && linkButton('', page(s.id, 'games?file=' + encodeURIComponent(f.name)), { icon: 'chess-knight', cls: 'ghost icon-only', title: 'View moves', 'aria-label': 'View moves for ' + f.name }),
              button('', { icon: 'download', cls: 'ghost', label: `Download ${f.name}`, onclick: get }),
              !f.uploading && button('', { icon: 'trash-2', cls: 'ghost', label: `Delete ${f.name}`, onclick: () => removeFile(s, f) }))));
        })))),
  h('div', { class: 'veil', 'aria-hidden': 'true' }, icon('upload'), `Store in ${folder || 'all files'}`));
  const waiting = files.filter(f => f.uploading);
  return [
    heading('Files', { actions: [input, button('Upload files', { icon: 'upload', cls: 'primary', onclick: pick })] }),
    waiting.length > 0 && panel('On the way to Lichess', {}, waiting.map(f => jobCard(f.uploading, f.name))),
    drop,
  ];
}

async function removeFile(s, f) {
  const gone = await ask({ title: 'Delete this file?', danger: true, ok: 'Delete file', working: 'Deleting',
    body: h('p', {}, h('strong', {}, f.name), ` is deleted for good, and with it ${plural(f.games, 'game')} on Lichess. What was sent today still counts.`),
    act: () => api('DELETE', filePath(s.id, f.name)) });
  if (!gone) return;
  toast('The file is deleted.');
  await reload();
}

async function upload(s, folder, files) {
  if (!files.length) return;
  if (!app.me.accepted && !await fairUse()) return;
  const { limits } = app.me;
  const large = files.filter(f => f.size > limits.file);
  if (large.length) throw new Error(`${large.map(f => f.name).join(', ')}: larger than ${size(limits.file)}. This small project does not take big files, to go easy on Lichess.`);
  const dismiss = toast('Working out how many games this takes.');
  const plans = [];
  try {
    for (const file of files) {
      const path = filePath(s.id, folder + file.name);
      plans.push({ file, path, ...await json('PUT', path + '?dry=1', file) });
    }
  } finally {
    dismiss();
  }
  const big = plans.filter(p => !p.direct);
  const rows = plans.map(p => {
    p.bar = h('progress', { max: 1, value: 0, hidden: true, 'aria-label': `Upload of ${p.file.name}` });
    p.state = h('small', {}, p.replaces ? 'Replaces the old one' : '');
    return h('tr', {}, h('td', {}, h('span', { class: 'name' }, p.file.name), h('div', {}, p.state, p.bar)), h('td', { class: 'r num' }, size(p.size)), h('td', { class: 'r num' }, size(p.compressed)), h('td', { class: 'r num' }, p.games.toLocaleString()));
  });
  await ask({
    title: files.length === 1 ? 'Upload this file?' : `Upload ${plural(files.length, 'file')}?`, ok: 'Upload', working: 'Uploading', wide: true,
    body: [
      h('div', { class: 'scroll boxed' }, h('table', {}, h('thead', {}, h('tr', {}, h('th', {}, 'File'), h('th', { class: 'r' }, 'Size'), h('th', { class: 'r' }, 'Packed'), h('th', { class: 'r' }, 'Games'))), h('tbody', {}, rows))),
      h('p', {}, `This takes ${plural(plans.reduce((n, p) => n + p.games, 0), 'game')}. ${plural(plans[0].left, 'game')} are left for the next 24 hours.`),
      big.length > 0 && callout([h('strong', {}, 'Large uploads put extra load on Lichess. '),
        `The queue can use ${limits.bigGames === limits.games ? 'all' : 'up to'} ${limits.bigGames.toLocaleString()} games per 24 hours. If you run out, other writes must wait. You can lower this budget in Settings.`], 'warn'),
      big.length > 0 && h('p', {}, `Estimated time: ${plural(Math.max(...big.map(p => p.days)), 'day')}. Sending can continue while locked whenever the server is awake. Keep the original until the upload finishes.`),
      big.length > 1 && callout('Only one big file can be on its way at a time, so the others will be refused.', 'bad'),
    ],
    act: async () => {
      while (plans.length) { // what is done is not sent again after an error
        const p = plans[0];
        p.bar.hidden = false;
        p.state.textContent = '';
        await send(p.path + '?queue=1', p.file, part => {
          p.bar.value = part;
          if (part === 1) { p.bar.removeAttribute('value'); p.state.textContent = p.direct ? 'Sending to Lichess and reading it back' : 'Encrypting it'; }
        }).catch(err => { p.bar.hidden = true; p.state.textContent = 'Not stored'; throw err; });
        p.bar.hidden = true;
        p.state.textContent = p.direct ? 'Stored' : 'On its way';
        plans.shift();
      }
      toast(files.length === 1 ? 'The file is stored.' : 'The files are stored.');
    },
  });
  await reload();
}

// ---- Games ----

const blockName = b => b.what === 'f' && b.kind === 'log' ? 'File entry' : KINDS[b.what]?.[0] ?? 'Data';

export async function gamesPage(s, signal, wanted) {
  let { blocks } = await json('GET', at(s.id) + 'blocks', undefined, signal);
  const params = new URLSearchParams(wanted);
  const file = params.get('file'), table = params.get('table');
  let description;
  if (file) {
    blocks = blocks.filter(b => b.kind === 'file' && b.what === 'f' && b.commit && b.about === file);
    description = `Encrypted data blocks for ${file}`;
  } else if (table) {
    blocks = blocks.filter(b => b.what === 's');
    const match = blocks.find(b => b.about.toLowerCase().includes(table.toLowerCase()));
    if (match) wanted = String(match.commit);
    description = `SQL changes for the whole database. ${match ? 'Opened the latest SQL note mentioning ' + table + '.' : 'No SQL note mentions ' + table + '.'} A commit can change several tables.`;
  }
  if (!blocks.length) return [heading('Games'), empty('chess-knight', 'No matching games', 'There are no stored blocks to replay here.', linkButton('All games', page(s.id, 'games')))];
  const viewer = h('section', { class: 'panel viewer' });
  const links = new Map();
  async function pick(b) {
    links.forEach((node, id) => node.setAttribute('aria-current', id === b.id));
    viewer.replaceChildren(h('div', { class: 'replay' }, h('div', { class: 'skeleton board' }), h('div', { class: 'stack' }, h('div', { class: 'skeleton line-1' }), h('div', { class: 'skeleton line-2' }))));
    viewer.setAttribute('aria-busy', 'true');
    try {
      const { games } = await json('GET', at(s.id) + 'blocks/' + b.id, undefined, signal);
      if (links.get(b.id).getAttribute('aria-current') !== 'true') return;
      viewer.replaceChildren(
        h('header', {}, h('div', {}, h('h2', {}, `${blockName(b)}${b.commit ? `, commit ${b.commit}` : ''}`), h('small', {}, `${b.about ? `${b.about}. ` : ''}${games.length === 1 ? 'One game is' : `${games.length} games are`} one encrypted block`)),
          linkButton('Lichess', b.study, { icon: 'external-link', cls: 'ghost', target: '_blank', rel: 'noopener' })),
        replay(games, b.id));
    } catch (err) {
      if (!signal.aborted) viewer.replaceChildren(h('div', { class: 'body' }, callout(err.message, 'bad'), h('div', {}, button('Try again', { onclick: () => pick(b) }))));
    } finally {
      viewer.removeAttribute('aria-busy');
    }
  }
  const list = h('div', { class: 'picks' }, blocks.map(b => {
    const node = h('button', { type: 'button', onclick: () => pick(b) }, icon(b.what === 'f' && b.kind !== 'log' ? 'file' : KINDS[b.what]?.[1] ?? 'chess-knight'),
      h('span', { class: 'grow' }, h('span', {}, `${blockName(b)}${b.commit ? ` #${b.commit}` : ''}`), b.about && h('small', {}, b.about)), h('small', { class: 'num' }, b.games));
    links.set(b.id, node);
    return node;
  }));
  const first = blocks.find(b => String(b.commit) === wanted) ?? blocks[0];
  if (first) pick(first);
  const total = blocks.reduce((n, b) => n + b.games, 0);
  return [
    heading('Games', { text: description || `Everything in this storage is ${plural(total, 'chess game')} on Lichess. Step through one and see which bits each move carries.`,
      actions: description && [linkButton('All games', page(s.id, 'games'))] }),
    h('div', { class: 'workbench games' }, h('aside', { class: 'panel' }, h('header', {}, h('h2', {}, plural(blocks.length, 'block')), h('small', {}, 'games')), list), viewer),
  ];
}

// ---- History ----

// Keep only the last open storage's log in memory. Commits are append-only.
let recent;
onchange(() => {
  if (!recent) return;
  const s = storage(recent.id);
  if (!app.me.connected || app.me.user !== recent.user || !s?.open || s.commits !== recent.commits.length) recent = undefined;
});

async function loadHistory(s, signal) {
  const user = app.me.user;
  const { commits } = await json('GET', at(s.id) + 'history', undefined, signal);
  if (!signal.aborted && user === app.me.user && storage(s.id)?.open) recent = { user, id: s.id, commits };
  return commits;
}

export function historyPage(s, signal) {
  const cached = recent?.id === s.id && recent.user === app.me.user ? recent.commits : null;
  const panel = h('section', { class: 'panel' }, cached ? timeline(s, cached) : h('p', { class: 'body muted', role: 'status' }, 'Loading commits…'));
  loadHistory(s, signal).then(commits => {
    if (!signal.aborted && commits.length !== cached?.length) panel.replaceChildren(...timeline(s, commits));
  }).catch(err => {
    if (signal.aborted) return;
    recent = undefined;
    panel.replaceChildren(h('div', { class: 'body' }, callout(err.message, 'bad'), h('div', {}, button('Try again', { onclick: app.route }))));
    if (err.status === 401 || err.status === 423) refresh().then(() => {
      if (!signal.aborted && (!app.me.connected || !storage(s.id)?.open)) return app.route();
    }).catch(oops);
  });
  return [
    heading('History', { text: 'Every change, the newest first. You can look at the database after any commit, and restore it.' }),
    panel,
  ];
}

function timeline(s, commits) {
  const list = h('ol', { class: 'timeline' });
  let shown = commits.length;
  const more = button('Show older', { onclick: () => add() });
  const add = () => {
    const end = shown;
    shown = Math.max(0, shown - 50);
    list.append(...commits.slice(shown, end).reverse().map(c => {
      const [name, iconName] = kind(c), last = c.commit === commits.length;
      return h('li', {}, h('span', { class: 'dot' }, icon(iconName)),
        h('div', { class: 'grow' }, h('div', { class: 'row' }, h('strong', {}, `${name}${c.restores ? ` of commit ${c.restores}` : ''}`), last && badge('Now', 'good')), c.note && h('code', {}, c.note),
          h('small', {}, `Commit ${c.commit}, ${when(c.time)}, ${plural(c.games, 'game')}`)),
        h('div', { class: 'row' }, linkButton('Games', page(s.id, `games?${c.commit}`), { cls: 'ghost', 'aria-label': `Games of commit ${c.commit}` }),
          c.kind === 's' && !last && linkButton('Look', page(s.id, `sql?${c.commit}`), { cls: 'ghost', icon: 'eye', 'aria-label': `Look at commit ${c.commit}` }),
          (c.kind === 's' || c.kind === 'c') && !last && button('Restore', { icon: 'rotate-ccw', cls: 'ghost', 'aria-label': `Restore commit ${c.commit}`, onclick: () => restore(s, c.commit) })));
    }));
    more.hidden = shown === 0;
  };
  add();
  return [list, h('footer', { class: 'row between' }, 'Files are not part of this: a deleted or replaced file is gone.', more)];
}

// ---- Connect ----

export function connectPage(s) {
  const { origin } = location;
  const base = `${origin}/api/v1`;
  const line = (label, value) => h('div', { class: 'copyline' }, h('span', { class: 'muted' }, label), h('code', {}, value), copyButton(value, 'Copy', { 'aria-label': `Copy ${label}` }));
  return [
    heading('Connect', { text: 'Use this storage from your own programs.', actions: [linkButton('API documentation', '/docs', { icon: 'book-open' })] }),
    keyPanel(s),
    panel('Connection', {}, line('Base URL', base), line('Header', 'Authorization: Bearer $CHESSDB_API_KEY'),
      h('small', {}, 'Keep the key in an environment variable. The API works at any time, whether or not the storage is open here.')),
    codeBlock('Examples', [
      ['bash', 'curl', `curl ${base}/sql \\
  -H "Authorization: Bearer $CHESSDB_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"sql": "SELECT * FROM openings WHERE eco = ?", "params": ["B20"]}'

curl ${base}/files/notes/hello.txt \\
  -H "Authorization: Bearer $CHESSDB_API_KEY" \\
  -T hello.txt`],
      ['javascript', 'JavaScript', `import { Client } from './chessdb.mjs'; // sdk/js in the repository

const db = new Client('${origin}', process.env.CHESSDB_API_KEY);

const { results } = await db.sql('SELECT * FROM openings WHERE eco = ?', ['B20']);
console.log(results[0].rows);

await db.put('notes/hello.txt', 'Hello', 'text/plain');`],
      ['python', 'Python', `import os
from chessdb import Client  # sdk/python in the repository

db = Client("${origin}", os.environ["CHESSDB_API_KEY"])

reply = db.sql("SELECT * FROM openings WHERE eco = ?", ["B20"])
print(reply["results"][0]["rows"])

db.put("notes/hello.txt", b"Hello", "text/plain")`],
      ['go', 'Go', `import chessdb "github.com/SayanNnd/Chess-DB/sdk/go"

db := chessdb.New("${origin}", os.Getenv("CHESSDB_API_KEY"))

reply, err := db.SQL(ctx, "SELECT * FROM openings WHERE eco = ?", "B20")
fmt.Println(reply.Results[0].Rows)

err = db.Put(ctx, "notes/hello.txt", "text/plain", []byte("Hello"))`],
    ]),
  ];
}

// ---- Settings of the storage ----

export async function storageSettings(s, signal) {
  const info = await json('GET', `storages/${s.id}`, undefined, signal);
  return [
    heading('Storage settings', { text: `Only for ${s.name}. The name cannot be changed, because it is part of the first game.` }),
    keyPanel(s),
    panel('Dashboard access', { aside: status(s) },
      h('p', { class: 'muted' }, s.open ? 'Locking removes the storage from this dashboard until you enter its storage key again. Programs with the API key go on.' : 'Open it with its storage key to see the data here.'),
      h('div', {}, s.open ? button('Lock now', { icon: 'lock', onclick: () => lockStorage(s) }) : linkButton('Open', page(s.id), { icon: 'lock-open' })),
      h('small', {}, app.me.autoLock ? 'It also locks by itself, see ' : 'It can also lock by itself, see ', h('a', { class: 'link', href: '#/settings' }, 'Settings'), '.')),
    panel('Export', {}, h('p', { class: 'muted' }, 'The whole database as a file that every SQLite program opens. Files are downloaded one by one on their page.'),
      h('div', {}, button('Export database', { icon: 'download', disabled: !s.open, onclick: () => download(at(s.id) + 'export', `${s.name}.sqlite`) }))),
    panel('Delete this storage', { cls: 'danger-zone' }, h('p', { class: 'muted' }, `Deletes the database, its history and ${plural(info.files, 'file')} here, and ${plural(info.games, 'game')} on Lichess. This cannot be undone. Export what you want to keep first.`),
      h('div', {}, button('Delete storage', { icon: 'trash-2', cls: 'danger', onclick: () => removeStorage(s) }))),
  ];
}
