// The frame around the pages: sidebar, top bar, search and routes.
import { button, callout, h, icon, json, linkButton, menu, oops, setPref, themeItems, when } from './dom.js';
import { accountPage, overview, settingsPage } from './account.js';
import { app, createStorage, fairUse, go, meter, onchange, openStorage, page, refresh, storage } from './core.js';
import { footer, landing } from './landing.js';
import { connectPage, dashboard, filesPage, gamesPage, historyPage, locked, sqlPage, storageSettings, tablesPage } from './storage.js';

// Name, icon, page, and whether it needs the storage to be open.
const TABS = [
  ['', 'Dashboard', 'gauge', dashboard], ['sql', 'SQL editor', 'square-terminal', sqlPage, true], ['tables', 'Tables', 'table-2', tablesPage, true],
  ['files', 'Files', 'folder', filesPage, true], ['games', 'Games', 'chess-knight', gamesPage, true], ['history', 'History', 'history', historyPage, true],
  ['connect', 'Connect', 'plug', connectPage], ['settings', 'Storage settings', 'sliders-horizontal', storageSettings],
];
const root = document.getElementById('app');
const parse = () => {
  const [path, detail] = location.hash.slice(2).split('?');
  const [view, id, tab = ''] = path.split('/');
  return { view, id, tab, detail };
};

// ---- Parts of the frame ----

const brand = () => h('a', { class: 'brand', href: '/#/' }, h('img', { src: '/icon.svg', alt: '', width: 24, height: 24 }), 'Chess-DB');
const themeButton = () => {
  const node = button('', { icon: document.documentElement.dataset.theme === 'light' ? 'sun' : 'moon', cls: 'ghost', label: 'Theme', 'aria-haspopup': 'menu', onclick: () => menu(node, themeItems()) });
  return node;
};
const signOut = async () => { await json('POST', 'logout').catch(() => {}); location.hash = '#/'; await refresh(); await route(); };

function sidebar() {
  const { view, id, tab } = parse(), s = app.current;
  const link = (href, name, iconName, current) => h('a', { href, 'aria-current': current && 'page' }, icon(iconName), name);
  const switcher = h('button', { type: 'button', class: 'switcher', 'aria-haspopup': 'menu', 'aria-label': s ? `Storage ${s.name}, switch` : 'Storages', onclick: () => menu(switcher, [
    app.me.storages.length > 0 && 'Storages',
    ...app.me.storages.map(o => [o.open ? 'lock-open' : 'lock', o.name, page(o.id, id && view === 's' ? tab : ''), o === s && icon('check')]),
    app.me.storages.length > 0 && null, ['plus', 'New storage', createStorage], ['key-round', 'Open with a key', openStorage]]) },
  icon('database'), h('span', { class: 'grow' }, s?.name ?? 'No storage yet'), icon('chevrons-up-down'));
  const { usage, limits } = app.me;
  return [
    brand(),
    h('div', { class: 'links' }, link('#/', 'Overview', 'layout-dashboard', !view)),
    h('div', { class: 'links' }, h('p', {}, 'Storage'), switcher, s && TABS.map(([key, name, iconName]) => link(page(s.id, key), name, iconName, view === 's' && key === tab))),
    h('div', { class: 'links' }, h('p', {}, 'You'), link('#/account', 'Account', 'circle-user-round', view === 'account'), link('#/settings', 'Settings', 'settings', view === 'settings')),
    h('a', { class: 'quota', href: '#/account' }, h('span', { class: 'row between' }, 'Games today', h('b', { class: 'num' }, `${usage.games} / ${limits.games}`)), meter(usage.games, limits.games, 'Games used today')),
  ];
}

function crumbs() {
  const { view, tab } = parse(), s = app.current;
  if (view !== 's' || !s) return [h('span', { 'aria-current': 'page' }, { account: 'Account', settings: 'Settings' }[view] ?? 'Overview')];
  return [h('a', { href: page(s.id) }, s.name), h('span', { class: 'slash', 'aria-hidden': 'true' }, '/'), h('span', { 'aria-current': 'page' }, TABS.find(t => t[0] === tab)?.[1])];
}

const side = h('nav', { id: 'side', popover: 'auto', 'aria-label': 'Main' });
const path = h('nav', { class: 'crumbs', 'aria-label': 'Where you are' });
const main = h('main', { id: 'main', tabindex: -1 });
const userButton = h('button', { type: 'button', class: 'btn ghost user', 'aria-haspopup': 'menu', onclick: () => menu(userButton, [
  app.me.user, ['circle-user-round', 'Account', '#/account'], ['settings', 'Settings', '#/settings'], ['book-open', 'API docs', '/docs'], null,
  ['log-out', app.me.hosted ? 'Sign out' : 'Disconnect Lichess', app.me.hosted ? () => signOut().catch(oops) : '#/account']]) });

function frame() {
  const inside = app.me.connected;
  if (root.dataset.frame === String(inside)) return;
  root.dataset.frame = inside;
  root.className = inside ? 'console' : 'site';
  if (!inside) {
    return root.replaceChildren(h('header', { class: 'masthead' }, h('div', {}, brand(), h('nav', { 'aria-label': 'Main' },
      h('a', { class: 'btn ghost wide-only', href: 'https://github.com/SayanNnd/Chess-DB', target: '_blank', rel: 'noopener' }, 'Source code'), linkButton('API docs', '/docs', { cls: 'ghost' }), themeButton()))), main, footer());
  }
  root.replaceChildren(side, h('div', { class: 'work' }, h('header', { class: 'topbar' },
    h('button', { type: 'button', class: 'btn ghost icon-only burger', popovertarget: 'side', 'aria-label': 'Menu' }, icon('menu')), path,
    h('button', { type: 'button', class: 'finder', 'aria-label': 'Search pages and actions', onclick: palette }, icon('search'), h('span', {}, 'Search'), h('kbd', {}, 'Ctrl K')),
    linkButton('Docs', '/docs', { icon: 'book-open', cls: 'ghost wide-only' }), themeButton(), userButton), main));
}

function drawFrame() {
  frame();
  if (!app.me.connected) return;
  const { view, id } = parse();
  app.current = (view === 's' && storage(id)) || storage(app.current?.id) || app.me.storages[0] || null;
  // The sidebar is drawn again on every change, and keeps the focus.
  const focus = side.contains(document.activeElement) && [...side.querySelectorAll('a, button')].indexOf(document.activeElement);
  side.replaceChildren(...sidebar().flat().filter(Boolean));
  if (focus !== false) side.querySelectorAll('a, button')[focus]?.focus();
  path.replaceChildren(...crumbs());
  userButton.replaceChildren(icon('user'), h('span', {}, app.me.user), icon('chevron-down'));
}

const banners = () => [
  app.me.paused && callout('All traffic to Lichess is paused by the person who runs this server. What is open can still be read. Nothing is lost.', 'warn'),
  app.me.suspended && callout('This account is suspended. You can read and export your data, but not write.', 'bad'),
  app.me.waitingUntil && callout(`Lichess asked for a pause. Waiting until ${when(app.me.waitingUntil)}.`, 'warn'),
];

// ---- Search ----

function palette() {
  if (document.querySelector('dialog')) return;
  const s = app.current;
  const all = [
    ['layout-dashboard', 'Overview', '#/'], ...app.me.storages.map(o => ['database', o.name, page(o.id), 'Storage']),
    ...(s ? TABS.slice(1).map(([key, name, iconName]) => [iconName, name, page(s.id, key), s.name]) : []),
    ['circle-user-round', 'Account', '#/account'], ['settings', 'Settings', '#/settings'], ['book-open', 'API documentation', '/docs'],
    ['plus', 'New storage', createStorage, 'Action'], ['key-round', 'Open a storage with its key', openStorage, 'Action'],
    ...['Light', 'Dark', 'System'].map((name, i) => [['sun', 'moon', 'monitor'][i], `${name} theme`, () => setPref('theme', name.toLowerCase()), 'Action']),
  ];
  let found = all, at = 0;
  const list = h('div', { role: 'listbox', id: 'found', 'aria-label': 'Results' });
  const run = item => { dialog.close(); if (typeof item[2] === 'string') { if (item[2][0] === '#') go(item[2]); else location.assign(item[2]); } else Promise.resolve(item[2]()).catch(oops); };
  const mark = to => {
    at = (to + found.length) % found.length || 0;
    [...list.children].forEach((node, i) => node.setAttribute('aria-selected', i === at));
    list.children[at]?.scrollIntoView({ block: 'nearest' });
    input.setAttribute('aria-activedescendant', found.length ? `found-${at}` : '');
  };
  const draw = () => {
    const words = input.value.toLowerCase().split(/\s+/);
    found = all.filter(item => words.every(w => `${item[1]} ${item[3] ?? ''}`.toLowerCase().includes(w)));
    list.replaceChildren(...found.length ? found.map((item, i) => h('div', { class: 'item', role: 'option', id: `found-${i}`, onclick: () => run(item), onpointermove: () => at !== i && mark(i) },
      icon(item[0]), h('span', { class: 'grow' }, item[1]), item[3] && h('small', {}, item[3]))) : [h('p', { class: 'muted' }, 'Nothing found.')]);
    if (found.length) mark(0);
  };
  const input = h('input', { role: 'combobox', 'aria-expanded': 'true', 'aria-controls': 'found', 'aria-label': 'Search pages and actions', placeholder: 'Search pages and actions', autocomplete: 'off', spellcheck: 'false', autofocus: true, oninput: draw, onkeydown: event => {
    if (event.key === 'ArrowDown') mark(at + 1); else if (event.key === 'ArrowUp') mark(at - 1); else if (event.key === 'Enter' && found.length) run(found[at]); else return;
    event.preventDefault();
  } });
  const dialog = h('dialog', { class: 'palette', 'aria-label': 'Search', onclose: () => dialog.remove(), onclick: event => { if (event.target === dialog) dialog.close(); } }, h('div', { class: 'query' }, icon('search'), input, h('kbd', {}, 'Esc')), list);
  draw();
  document.body.append(dialog);
  dialog.showModal();
}

// ---- Routes ----

let current = new AbortController(), shown;

const skeleton = () => [h('div', { class: 'skeleton line-1' }), h('div', { class: 'skeleton box' }), h('div', { class: 'skeleton box tall' })];

async function route() {
  current.abort();
  current = new AbortController();
  const { signal } = current, { view, id, tab, detail } = parse();
  drawFrame();
  const key = location.hash;
  // What is on the page stays until the next one is ready, or it takes too long.
  const slow = setTimeout(() => { if (key !== shown) { main.replaceChildren(...skeleton()); main.setAttribute('aria-busy', 'true'); } }, 180);
  let content;
  try {
    const s = view === 's' && storage(id), found = TABS.find(t => t[0] === tab);
    if (!app.me.connected) content = landing();
    else if (s && found) content = found[4] && !s.open ? [h('h1', { class: 'sr-only' }, found[1]), locked(s)] : await found[3](s, signal, detail);
    else if (view === 'account') content = await accountPage(signal);
    else if (view === 'settings') content = settingsPage();
    else if (view) { clearTimeout(slow); return go('#/'); } else content = overview();
  } catch (err) {
    clearTimeout(slow);
    if (signal.aborted) return;
    if (err.status === 423 || err.status === 401) { // locked elsewhere, or signed out
      await refresh().catch(oops);
      if (!app.me.connected || !storage(id)?.open) return route();
    }
    content = [h('h1', {}, 'This page could not be loaded'), callout(err.message, 'bad'), h('div', {}, button('Try again', { icon: 'refresh-cw', onclick: route }))];
  }
  clearTimeout(slow);
  if (signal.aborted) return;
  main.removeAttribute('aria-busy');
  main.dataset.page = app.me.connected ? view === 's' ? tab || 'dashboard' : view || 'overview' : 'landing';
  main.replaceChildren(...[app.me.connected && banners(), content].flat(Infinity).filter(Boolean));
  shown = key;
  document.title = app.me.connected ? `${path.textContent.replace('/', ' / ')} - Chess-DB` : 'Chess-DB, a SQL database stored as chess games';
}
app.route = route;

// The hash is the route, so the skip link cannot use it.
document.querySelector('.skip').addEventListener('click', event => { event.preventDefault(); main.focus(); });
addEventListener('hashchange', async () => {
  if (side.matches(':popover-open')) side.hidePopover();
  await route();
  main.focus({ preventScroll: true });
  scrollTo(0, 0);
});
addEventListener('keydown', event => {
  if (event.key.toLowerCase() !== 'k' || !(event.ctrlKey || event.metaKey) || !app.me.connected) return;
  event.preventDefault();
  palette();
});
addEventListener('prefs', () => { // the icon of the theme button
  const node = root.querySelector('[aria-label="Theme"]');
  node?.replaceChildren(icon(document.documentElement.dataset.theme === 'light' ? 'sun' : 'moon'));
});
onchange(drawFrame);

// Keeps counts and big files current, without disturbing what is typed.
setInterval(async () => {
  if (document.hidden || !app.me.connected) return;
  const before = JSON.stringify(app.me);
  await refresh().catch(() => {});
  if (JSON.stringify(app.me) !== before && !location.hash.slice(2) && !document.querySelector('dialog, .menu') && !main.contains(document.activeElement)) route();
}, 15_000);

try {
  await refresh();
  await route();
  if (app.me.connected && !app.me.accepted) fairUse().catch(oops);
} catch (err) {
  root.replaceChildren(h('div', { class: 'notice' }, h('h1', {}, 'Chess-DB'), h('p', { class: 'error' }, err.message), h('div', {}, button('Try again', { icon: 'refresh-cw', onclick: () => location.reload() }))));
}
