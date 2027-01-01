// What the pages of the console share.
import { api, ask, badge, button, callout, copyButton, field, h, icon, json, panel, plural, save, size, toast } from './dom.js';

export const app = { me: { storages: [] }, route: null, current: null };

const listeners = [];
export const onchange = f => listeners.push(f);
export async function refresh() {
  app.me = { storages: [], ...await json('GET', 'me') };
  listeners.forEach(f => f());
}

export const storage = id => app.me.storages.find(s => s.id === id);
export const at = id => `storages/${id}/`;
export const page = (id, path = '') => `#/s/${id}${path && '/' + path}`;
export const go = hash => { if (location.hash === hash) app.route(); else location.hash = hash; };
export async function reload() { await refresh(); await app.route(); }

export const status = s => s.open ? badge('Open', 'good', 'lock-open') : badge('Locked', '', 'lock');

export const heading = (title, { badge: mark, text, actions } = {}) => h('header', { class: 'heading' },
  h('div', {}, h('div', { class: 'row' }, h('h1', {}, title), mark), text && h('p', { class: 'muted' }, text)), actions && h('div', { class: 'row' }, actions));

export const meter = (value, limit, label) => {
  const fill = h('span', { class: value > limit * .9 ? 'high' : '' });
  fill.style.width = `${Math.min(100, value / limit * 100)}%`;
  return h('div', { class: 'meter', role: 'meter', 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': limit, 'aria-valuenow': Math.min(value, limit) }, value > 0 && fill);
};

export const PARTS = [['SQL', 'databaseBytes', ''], ['Files', 'fileBytes', 'c2'], ['History', 'historyBytes', 'c3']];
export const partSize = (s, key) => s[key] + (key === 'fileBytes' ? s.waitingBytes : 0);

export function space(storages, limit) {
  const sums = PARTS.map(([, key]) => storages.reduce((n, s) => n + partSize(s, key), 0));
  const used = sums.reduce((a, b) => a + b, 0);
  const segment = (n, cls) => { const node = h('span', { class: cls }); node.style.flexGrow = n; node.style.flexBasis = 0; return n > 0 && node; };
  return h('div', { class: 'stack tight' },
    h('div', { class: 'meter tall', role: 'img', 'aria-label': PARTS.map(([name], i) => `${name} ${size(sums[i])}`).join(', ') },
      PARTS.map(([, , cls], i) => segment(sums[i], cls)), segment(Math.max(0, limit - used), 'free')),
    h('ul', { class: 'legend' }, PARTS.map(([name, , cls], i) => h('li', {}, h('i', { class: cls }), name, h('b', {}, size(sums[i])))),
      h('li', {}, 'Free', h('b', {}, size(Math.max(0, limit - used))))));
}

export function history(days, tall) {
  const byDay = new Map(days.map(d => [d.day, d.games]));
  const list = Array.from({ length: 14 }, (_, i) => new Date(Date.now() - (13 - i) * 864e5).toISOString().slice(0, 10));
  const top = Math.max(1, ...days.map(d => d.games));
  // A round number above the highest day, for the scale.
  const unit = 10 ** Math.floor(Math.log10(top)), max = [1, 2, 4, 5, 10].map(n => n * unit).find(n => n >= top);
  const label = day => new Date(day + 'T12:00Z').toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
  return h('div', { class: `chart ${tall ? 'tall' : ''}`, role: 'img', 'aria-label': `Games per day: ${list.map(d => `${label(d)} ${byDay.get(d) ?? 0}`).join(', ')}` },
    h('div', { class: 'scale' }, h('span', {}, max.toLocaleString()), h('span', {}, max > 1 && (max / 2).toLocaleString()), h('span', {}, 0)),
    h('div', { class: 'plot' }, list.map((day, i) => {
      const n = byDay.get(day) ?? 0;
      const bar = h('span', { class: 'bar' });
      bar.style.height = `${n / max * 100}%`;
      return h('div', { class: i > 9 ? 'late' : '' }, n > 0 && bar, h('span', { class: 'tip' }, h('b', {}, plural(n, 'game')), ` ${label(day)}`), i % 3 === 1 && h('small', {}, label(day)));
    })));
}

// ---- Fair use ----

export const fairUse = () => ask({
  title: 'Please be kind to Lichess',
  body: [
    h('p', {}, 'Lichess runs on donations. Each write creates games on its servers. Please keep experiments small.'),
    h('ul', {}, h('li', {}, `${size(app.me.limits.file)} for one file, ${size(app.me.limits.bytes)} for a whole account`),
      h('li', {}, `${app.me.limits.games.toLocaleString()} games per 24 hours, shared by files and database writes`)),
    h('p', {}, 'Working around the limits, or using several accounts, is not tolerated and gets an account suspended.'),
  ],
  ok: 'Accept and continue', cancel: 'Not now',
  act: () => api('POST', 'accept'),
}).then(async ok => { if (ok) await reload(); return Boolean(ok); });

// ---- Create, open, delete ----

export async function createStorage() {
  if (!app.me.accepted && !await fairUse()) return;
  const made = await ask({
    title: 'New storage', ok: 'Create storage', working: 'Storing the first games',
    body: [h('p', {}, 'A SQL database and a place for files, encrypted with a key of its own.'),
      field('Name', h('input', { class: 'input', name: 'name', required: true, maxlength: 60, autocomplete: 'off', autofocus: true, placeholder: 'my-project' }), 'Only you and this server see it. It cannot be changed later.')],
    act: async form => ({ ...await json('POST', 'storages', { name: form.get('name').trim() }), name: form.get('name').trim() }),
  });
  if (!made) return;
  await showSecret({
    title: `Save the key of ${made.name}`, secret: made.key, file: `${made.name} storage key.txt`,
    text: [h('p', {}, h('strong', {}, 'This is the only time you see this key.'), ' Only this key opens the storage in the dashboard again, for example after the server restarts, or on another server.'),
      callout('Nobody can recover a lost key: not the person who runs this server, and not Lichess.', 'warn')],
  });
  await refresh();
  go(page(made.id));
}

// showSecret cannot be left before the key was copied or saved, and that confirmed.
function showSecret({ title, secret, file, text }) {
  const box = h('input', { type: 'checkbox', required: true, disabled: true });
  const hint = h('small', {}, 'Copy or download the key first');
  const taken = () => { box.disabled = false; hint.hidden = true; };
  const warn = event => event.preventDefault();
  addEventListener('beforeunload', warn);
  return ask({
    title, cancel: null, ok: 'Done',
    body: [text,
      h('output', { class: 'secret', tabindex: 0, 'aria-label': 'Key', oncopy: taken }, secret),
      h('div', { class: 'row' }, copyButton(secret, 'Copy key', { cls: 'primary', oncopied: taken }),
        button('Download as a file', { icon: 'download', onclick: () => { save(new Blob([secret + '\n']), file); taken(); } })),
      h('label', { class: 'check' }, box, h('span', {}, 'I saved it in a safe place, such as a password manager ', hint))],
  }).finally(() => removeEventListener('beforeunload', warn));
}

export const keyInput = () => h('input', { class: 'input mono', name: 'key', type: 'password', required: true, autocomplete: 'off', spellcheck: 'false', placeholder: 'cdbkey_...' });
export const openWith = (key, s) => json('POST', 'open', { key: key.trim(), storage: s?.id ?? '' });

export async function openStorage() {
  const input = keyInput();
  input.autofocus = true;
  const opened = await ask({
    title: 'Open a storage with its key', ok: 'Open storage', working: 'Reading it from Lichess',
    body: [field('Storage key', input),
      h('p', {}, 'This also brings back a storage made on another computer or server, if it is on this Lichess account. Do not write to one storage from two servers at once.')],
    act: form => openWith(form.get('key')),
  });
  if (!opened) return;
  await refresh();
  go(page(opened.id));
}

export async function lockStorage(s) {
  await api('POST', at(s.id) + 'lock');
  toast(`${s.name} is locked in the dashboard.${s.apiKey ? ' Programs with its API key go on.' : ''}`);
  await reload();
}

export async function removeStorage(s) {
  const gone = await ask({
    title: `Delete ${s.name}?`, danger: true, ok: 'Delete storage', working: 'Deleting',
    body: [
      h('p', {}, `Its database, its history and ${plural(s.files, 'file')} are gone for good, its API key stops working, and its ${plural(s.games, 'game')} are deleted from Lichess. Only games made by this app are touched.`),
      field(h('span', {}, 'Type ', h('strong', {}, s.name), ' to confirm'), h('input', { class: 'input', name: 'name', required: true, autocomplete: 'off', autofocus: true })),
    ],
    act: form => json('DELETE', `storages/${s.id}`, { name: form.get('name') }),
  });
  if (!gone) return;
  toast(`${s.name} is deleted. ${plural(gone.games, 'game')} will be removed from Lichess.`);
  await refresh();
  go('#/');
}

// ---- API key ----

async function makeKey(s) {
  if (s.apiKey && !await ask({ title: 'Replace the API key?', danger: true, ok: 'Replace key', body: h('p', {}, 'Programs that use the current key stop working at once.') })) return;
  const { key } = await json('POST', at(s.id) + 'apikey');
  await showSecret({
    title: 'Save the API key', secret: key, file: `${s.name} API key.txt`,
    text: [h('p', {}, h('strong', {}, 'This is the only time you see it.'), ` It works at any time, also while ${s.name} is locked here and after the server restarts.`),
      callout('It reads and changes everything in this storage, so keep it as safe as the storage key. Never put it in a web page or a repository.', 'warn')],
  });
  await keyChanged(s, true);
}

// The mutation already succeeded. Don't hold the Connect page on another dashboard request.
async function keyChanged(s, active) {
  const current = storage(s.id);
  if (!current) return reload();
  current.apiKey = active;
  current.oldApiKey = false;
  await app.route();
}

async function revokeKey(s) {
  if (!await ask({ title: 'Revoke the API key?', danger: true, ok: 'Revoke key', working: 'Revoking', body: h('p', {}, 'Programs that use it stop working at once. The data stays.'), act: () => api('DELETE', at(s.id) + 'apikey') })) return;
  toast('The API key is revoked.');
  await keyChanged(s, false);
}

export const keyPanel = s => panel('API key', {
  aside: s.apiKey ? s.oldApiKey ? badge('Needs an update', 'warn') : badge('Active', 'good') : badge('None'),
  footer: `${plural(s.apiRequests, 'request')} today. At most ${app.me.limits.requests} a minute.`,
},
  h('p', { class: 'muted' }, s.apiKey ? 'Programs with this key read and change this storage at any time, also while it is locked here. The server cannot show the key again.'
    : 'With an API key your programs use this storage at any time, also while it is locked here. They need nothing else.'),
  s.oldApiKey && callout('This key was made by an earlier version. Use it once while this storage is open, or replace it. Until then it stops working when the storage is locked.', 'warn'),
  h('div', { class: 'row' },
    button(s.apiKey ? 'Replace key' : 'Create API key', { icon: 'key-round', cls: s.apiKey ? '' : 'primary', disabled: !s.open, onclick: () => makeKey(s) }),
    s.apiKey && button('Revoke', { cls: 'danger', onclick: () => revokeKey(s) }),
    !s.open && h('small', {}, `Open the storage to ${s.apiKey ? 'replace' : 'create'} a key.`)));

// ---- Big files ----

export function jobCard(job, name) {
  const s = storage(job.storage);
  const change = (action, text, iconName) => button(text, { icon: iconName, onclick: async () => {
    if (action === 'cancel' && !await ask({ title: 'Cancel this upload?', danger: true, ok: 'Cancel upload', cancel: 'Keep sending',
      body: h('p', {}, `${plural(job.sentGames, 'game')} already sent will be deleted from Lichess. They still count for today.`) })) return;
    await api('POST', `jobs/${job.id}/${action}`);
    await reload();
  } });
  const state = {
    sending: ['Sending', 'accent'], checking: ['Checking', 'accent'], finishing: [s?.open ? 'Finishing' : 'Waiting for the key', s?.open ? 'accent' : 'warn'], paused: ['Paused', 'warn'],
  }[job.state];
  const note = { sending: `About done ${new Date(job.estimatedDone).toLocaleDateString(undefined, { dateStyle: 'medium' })}.`, checking: 'All games are sent and are being read back once more.',
    finishing: s?.open ? 'Everything is checked. It is being added to the storage.' : 'Everything is on Lichess. Open the storage once, or let a program use it, to finish.', paused: job.problem || 'Paused by you.' }[job.state];
  return h('div', { class: 'job' },
    h('div', { class: 'row between' }, h('div', { class: 'row' }, h('strong', { class: 'name' }, name ?? `Big file in ${s?.name ?? 'a storage'}`), badge(...state)),
      h('span', { class: 'muted num' }, `${job.sentGames.toLocaleString()} / ${job.games.toLocaleString()} games`)),
    meter(job.sentGames, job.games, 'Sent'),
    h('div', { class: 'row between' }, h('p', { class: 'muted' }, `${size(job.size)}. ${note} ${job.problem && job.state !== 'paused' ? job.problem : ''}`),
      h('div', { class: 'row' }, job.state === 'paused' ? change('resume', 'Resume', 'play') : change('pause', 'Pause', 'pause'), change('cancel', 'Cancel', 'x'))));
}
