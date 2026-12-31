// The pages about the whole account: overview, account and settings.
import { api, ask, badge, button, callout, empty, field, h, icon, json, outside, panel, plural, prefs, segments, setPref, size, time, toast, when } from './dom.js';
import { createBoard, prepare } from './board.js';
import { app, createStorage, heading, history, jobCard, meter, openStorage, page, PARTS, partSize, refresh, reload, space, status, storage } from './core.js';

const stat = (label, value, of, more) => h('div', {}, h('dt', {}, label), h('dd', {}, value, of && h('small', {}, ` of ${of}`)), more);
const nextFree = usage => usage.nextFree ? h('small', {}, 'The first ones free up ', time(usage.nextFree)) : h('small', {}, 'All of them are free');

// ---- Overview ----

export function overview() {
  const { usage, limits, storages, jobs, activity } = app.me;
  const requests = storages.reduce((n, s) => n + s.apiRequests, 0);
  const row = s => h('tr', { class: 'go', onclick: event => { if (!event.target.closest('a')) location.hash = page(s.id); } },
    h('td', {}, h('a', { class: 'name', href: page(s.id) }, s.name)), h('td', {}, status(s)),
    h('td', { class: 'r num' }, size(s.databaseBytes)), h('td', { class: 'r num' }, s.files.toLocaleString()),
    h('td', { class: 'r num' }, s.games.toLocaleString()), h('td', {}, s.apiKey ? s.oldApiKey ? badge('Needs an update', 'warn') : 'Active' : h('span', { class: 'muted' }, 'None')),
    h('td', { class: 'muted' }, time(s.created)));
  return [
    heading('Overview', { actions: [button('Open with a key', { icon: 'key-round', onclick: openStorage }), button('New storage', { icon: 'plus', cls: 'primary', onclick: createStorage })] }),
    h('dl', { class: 'stats' },
      stat('Games in the last 24 hours', usage.games.toLocaleString(), limits.games.toLocaleString(), [meter(usage.games, limits.games, 'Games used'), nextFree(usage)]),
      stat('Space', size(usage.bytes), size(limits.bytes), meter(usage.bytes, limits.bytes, 'Space used')),
      stat('Storages', storages.length, limits.storages, meter(storages.length, limits.storages, 'Storages used')),
      stat('API requests today', requests.toLocaleString(), null, h('small', {}, `Up to ${limits.requests} a minute for each storage`))),
    storages.length === 0
      ? h('section', { class: 'panel' }, empty('database', 'Create your first storage', 'A storage is a SQL database and a place for files, encrypted with its own key and kept as chess games in your Lichess account.',
        button('New storage', { icon: 'plus', cls: 'primary', onclick: createStorage }), button('I have a key already', { onclick: openStorage })))
      : panel('Storages', { body: false }, h('div', { class: 'scroll' }, h('table', { class: 'wide' }, h('thead', {}, h('tr', {},
        h('th', {}, 'Name'), h('th', {}, 'Dashboard'), h('th', { class: 'r' }, 'SQL'), h('th', { class: 'r' }, 'Files'), h('th', { class: 'r' }, 'Games'), h('th', {}, 'API key'), h('th', {}, 'Created'))),
      h('tbody', {}, storages.map(row))))),
    jobs.length > 0 && panel('Big files on their way to Lichess', {}, jobs.map(j => jobCard(j))),
    h('div', { class: 'split' },
      panel('Games per day', { note: 'sent to Lichess in the last 14 days, UTC' }, app.me.history.length ? history(app.me.history, true) : empty('chess-knight', 'No games yet', 'Each write to a storage sends a few games. They show up here.')),
      panel('Activity', { body: false }, activity.length ? h('ul', { class: 'activity' }, activity.slice(0, 8).map(e => h('li', {}, h('span', {}, e.text, storage(e.storage) && h('small', {}, ` in ${storage(e.storage).name}`)), h('small', {}, time(e.at)))))
        : empty('history', 'Nothing yet', 'What happens in your storages is listed here.'))),
  ];
}

// ---- Account ----

export async function accountPage(signal) {
  const { me } = app, { usage, limits } = me;
  const info = await json('GET', 'account', undefined, signal);
  const connect = async () => { location.assign((await json('POST', 'login')).url); };
  const disconnect = async () => {
    if (!me.hosted && !await ask({ title: 'Disconnect Lichess?', ok: 'Disconnect', danger: true, working: 'Disconnecting',
      body: h('p', {}, 'The permission is given back to Lichess, all storages are locked, and programs with an API key get errors until you connect again. Nothing is deleted.') })) return;
    await api('POST', 'logout');
    location.hash = '#/';
    await reload();
  };
  const facts = rows => h('dl', { class: 'facts' }, rows.filter(Boolean).map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]));
  const names = { 'study:read': 'read your studies', 'study:write': 'create and change studies' };
  const state = me.suspended ? badge('Suspended', 'bad') : me.accepted ? badge('Active', 'good') : badge('Notice not accepted', 'warn');
  const sessions = info.sessions ?? [];
  return [
    heading('Account', { text: 'Your Lichess connection, what you use, and what this server keeps.' }),
    me.suspended && callout('This account is suspended by the person who runs this server. You can read and export everything, but not write. Ask them if you think that is a mistake.', 'bad'),
    panel('Lichess', { aside: badge('Connected', 'good', 'check') },
      facts([['Username', outside(info.user, info.profile)],
        ['Permissions', `May ${info.permissions.map(p => names[p] ?? p).join(' and ')}. It cannot play, chat or see your password.`],
        ['Connected', info.connected ? when(info.connected) : 'Not recorded, before an update'], ['First seen here', when(info.since)], ['Status', state],
        info.accepted && ['Fair-use notice', `Accepted ${when(info.accepted)}`]]),
      h('div', { class: 'row' }, button('Reconnect', { icon: 'refresh-cw', onclick: connect }), button(me.hosted ? 'Sign out' : 'Disconnect', { icon: 'log-out', onclick: disconnect })),
      h('small', {}, me.hosted ? 'Signing out locks your storages in the dashboard. Programs with an API key go on.' : 'Reconnecting asks Lichess for a new permission. Disconnecting stops programs with an API key too.')),
    panel('Usage', {},
      h('dl', { class: 'usage' }, [['Games in the last 24 hours', usage.games, limits.games, String],
        ['Of those, for big files', usage.bigGames, limits.bigGames, String],
        ['New Lichess studies in 24 hours', usage.studies, limits.studies, String],
        ['Games of everyone on this server', usage.serverGames, limits.serverGames, n => n.toLocaleString()],
        ['Storages', me.storages.length, limits.storages, String],
        ['Big files on their way', me.jobs.length, 1, String]].map(([label, used, limit, text]) =>
        h('div', {}, h('dt', {}, label), h('dd', { class: 'num' }, `${text(used)} / ${text(limit)}`), meter(used, limit, label)))),
      h('p', { class: 'muted' }, 'Counted over the last 24 hours, not from midnight. ', nextFree(usage), '. Only games sent by this app are counted.'),
      me.gamesToDelete > 0 && callout(`${plural(me.gamesToDelete, 'game')} are waiting to be deleted from Lichess.`),
      me.history.length > 0 && [h('h3', {}, 'Games per day'), history(me.history)]),
    panel('Space', { note: `${size(usage.bytes)} of ${size(limits.bytes)} used` }, space(me.storages, limits.bytes),
      me.storages.length > 0 && h('div', { class: 'scroll bleed' }, h('table', {}, h('thead', {}, h('tr', {}, h('th', {}, 'Storage'), PARTS.map(([name]) => h('th', { class: 'r' }, name)), h('th', { class: 'r' }, 'Total'))),
        h('tbody', {}, me.storages.map(s => h('tr', {}, h('td', {}, h('a', { class: 'name', href: page(s.id) }, s.name)), PARTS.map(([, key]) => h('td', { class: 'r num' }, size(partSize(s, key)))),
          h('td', { class: 'r num' }, size(PARTS.reduce((n, [, key]) => n + partSize(s, key), 0))))))))),
    me.hosted && panel('Sessions', { aside: button('Sign out everywhere', { icon: 'log-out', onclick: async () => {
      if (!await ask({ title: 'Sign out everywhere?', ok: 'Sign out everywhere', body: h('p', {}, 'Every browser is signed out, this one too, and all storages are locked in the dashboard. Programs with an API key go on.'), act: () => api('DELETE', 'sessions') })) return;
      location.hash = '#/';
      await reload();
    } }), body: false }, h('ul', { class: 'activity' }, sessions.map(s => h('li', {},
      h('span', {}, s.started ? `Signed in ${when(s.started)}` : 'Signed in some time ago', ' ', s.current && badge('This browser', 'accent')), h('small', {}, 'ends ', time(s.expires)))))),
    panel('Limits and fair use', { cls: 'prose' },
      h('p', {}, `Everything here is small on purpose. Lichess is a free service that runs on donations, and it does not know or endorse this project. One file may have ${size(limits.file)}, an account ${size(limits.bytes)}, and one database ${size(limits.database)}.`),
      h('p', {}, 'Working around the limits, or using several accounts, is not tolerated and gets an account suspended.')),
    panel('What this server keeps', { cls: 'prose', id: 'keeps' }, keeps(me)),
    panel('Delete the account', { cls: 'danger-zone' },
      h('div', { class: 'two' },
        h('div', {}, h('h3', {}, 'Removed from this server'), h('ul', { class: 'bullets' }, h('li', {}, 'The Lichess permission, which is given back'), h('li', {}, 'All API keys, settings and sessions'), h('li', {}, 'The list of storages, activity and big files that are not finished'))),
        h('div', {}, h('h3', {}, 'Stays'), h('ul', { class: 'bullets' }, h('li', {}, 'The games in your Lichess studies. Your storage keys still open them on another server. To remove them too, delete the storages first and wait until the games are gone'), h('li', {}, 'How many games you sent, for some weeks, because the limits need it')))),
      me.jobs.length > 0 && callout('A big file is still being sent. It will be lost.', 'warn'),
      me.gamesToDelete > 0 && callout(`${plural(me.gamesToDelete, 'game')} are still waiting to be deleted from Lichess, and would stay there.`, 'warn'),
      h('div', {}, button('Delete account', { icon: 'trash-2', cls: 'danger', onclick: async () => {
        if (!await ask({ title: 'Delete your account here?', danger: true, ok: 'Delete account', working: 'Deleting',
          body: [h('p', {}, 'This cannot be undone.'), field(h('span', {}, 'Type ', h('strong', {}, me.user), ' to confirm'), h('input', { class: 'input', name: 'name', required: true, autocomplete: 'off', autofocus: true }))],
          act: form => api('DELETE', 'account', { name: form.get('name') }) })) return;
        location.hash = '#/';
        await reload();
        toast('Your account here is deleted.');
      } }))),
  ];
}

export const keeps = me => h('ul', { class: 'bullets' },
  h('li', {}, `Your Lichess username, and the permission to read and write your studies${me.hosted ? ', encrypted' : ''}.`),
  h('li', {}, 'Names, sizes and study addresses of your storages, daily counts, and the last events. No data, file names or SQL.'),
  h('li', {}, 'Big files, encrypted, until all of their games are on Lichess.'),
  h('li', {}, 'For each API key, a copy of the storage key that only this API key can decrypt. Neither key itself is saved. While a storage is open or a program uses it, its key is in memory.'),
  h('li', {}, 'Lichess sees only encrypted chess games.'),
  me.hosted && h('li', {}, 'The person who runs this server could read a storage from memory while it is in use. If you do not trust them, run your own copy.'));

// ---- Settings ----

const IDLE = [[0, 'Never'], [15, 'After 15 minutes'], [30, 'After 30 minutes'], [60, 'After 1 hour'], [240, 'After 4 hours'], [1440, 'After 1 day']];
const SAMPLE = ['e2e4 e4', 'e7e5 e5', 'g1f3 Nf3', 'b8c6 Nc6', 'f1b5 Bb5'].map(m => m.split(' ')).map(([uci, san]) => ({ uci, san, bits: '', legal: 1 }));

export function settingsPage() {
  const { limits, autoLock } = app.me;
  const line = (title, text, control, id) => h('div', { class: 'setting' }, h('div', {}, h('h3', { id }, title), h('p', { class: 'muted' }, text)), h('div', {}, control));
  const select = (name, label, options, after) => h('select', { class: 'select', 'aria-label': label, onchange: event => { setPref(name, Number(event.target.value)); after?.(); } },
    options.map(([value, text]) => h('option', { value, selected: prefs[name] === value }, text)));

  const board = createBoard(), game = prepare({ bitOffset: 0, moves: SAMPLE });
  const draw = () => board.show(game, SAMPLE.length, 'example');
  draw();
  const toggle = h('input', { type: 'checkbox', checked: prefs.coordinates, 'aria-label': 'Show coordinates', onchange: () => { setPref('coordinates', toggle.checked); draw(); } });

  const lock = h('select', { class: 'select', 'aria-label': 'Lock storages automatically', onchange: async () => {
    try { await api('PUT', 'settings', { autoLock: Number(lock.value) }); toast('Saved.'); await refresh(); } catch (err) { toast(err.message, true); lock.value = app.me.autoLock; }
  } }, (IDLE.some(([n]) => n === autoLock) ? IDLE : [...IDLE, [autoLock, `After ${autoLock} minutes`]]).map(([value, text]) => h('option', { value, selected: autoLock === value }, text)));
  const games = h('input', { class: 'input short', type: 'number', name: 'games', min: 63, max: limits.maxBigGames, value: limits.bigGames, required: true, 'aria-label': 'Games a day for big files' });

  return [
    heading('Settings', { text: 'For your account. A storage has its own settings, in its menu.' }),
    panel('Appearance', { note: 'kept in this browser' },
      line('Theme', 'System follows your computer.', segments('Theme', 'theme', [['system', 'System', 'monitor'], ['light', 'Light', 'sun'], ['dark', 'Dark', 'moon']], prefs.theme, v => setPref('theme', v)))),
    panel('Chessboard', { note: 'kept in this browser' }, h('div', { class: 'board-settings' }, h('div', {},
      line('Colours', 'The squares of the board.', segments('Colours', 'board', [['slate', 'Slate'], ['walnut', 'Walnut'], ['green', 'Green'], ['sand', 'Sand']], prefs.board, v => setPref('board', v))),
      line('Side at the bottom', 'Which side you look from.', segments('Side at the bottom', 'side', [['white', 'White'], ['black', 'Black']], prefs.side, v => { setPref('side', v); draw(); })),
      line('Coordinates', 'Letters and numbers on the edge.', h('label', { class: 'check' }, toggle, 'Show')),
      line('Replay speed', 'Time for each move when a game plays by itself.', select('speed', 'Replay speed', [[1200, 'Slow'], [700, 'Normal'], [300, 'Fast'], [120, 'Very fast']]))),
    h('div', { class: 'sample' }, board.node))),
    panel('SQL editor and tables', { note: 'kept in this browser' },
      line('Font size', 'Of the SQL editor.', select('editorSize', 'Font size', [[12, '12 px'], [13, '13 px'], [14, '14 px'], [16, '16 px'], [18, '18 px']])),
      line('Rows on a page', 'In tables and results.', select('rows', 'Rows on a page', [[25, '25'], [50, '50'], [100, '100'], [200, '200'], [500, '500']]))),
    panel('Security', { note: 'kept on the server' },
      line('Lock storages automatically', 'Locks an open storage in the dashboard when you have not used it for a while.', lock),
      callout(['You need the storage key to open it again. This is about the dashboard only: programs with an API key go on at any time. To stop them, revoke the key in the settings of the storage.'])),
    panel('Big files', { note: 'kept on the server' },
      line('Games a day for big files', `A big file may use this many of your ${limits.games} games a day, from 63 to ${limits.maxBigGames}. The rest stays free for normal writes.`,
        h('form', { class: 'row', onsubmit: async event => {
          event.preventDefault();
          try { await api('PUT', 'settings', { bigGames: games.valueAsNumber }); toast('Saved.'); await refresh(); } catch (err) { toast(err.message, true); }
        } }, games, h('button', { class: 'btn' }, 'Save')))),
  ];
}
