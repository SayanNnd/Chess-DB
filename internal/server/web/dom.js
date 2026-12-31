// The parts that every page is made of.

const SVG = 'http://www.w3.org/2000/svg';

// h makes an element. Text is always set as text, never as HTML.
export function h(tag, props, ...children) {
  const node = document.createElement(tag);
  for (const [name, value] of Object.entries(props ?? {})) {
    if (name.startsWith('on')) node.addEventListener(name.slice(2), value);
    else if (value === true) node.setAttribute(name, '');
    else if (value !== false && value != null) node.setAttribute(name, value);
  }
  node.append(...children.flat(Infinity).filter(c => c != null && c !== false && c !== ''));
  return node;
}

export function sprite(href, cls) {
  const svg = document.createElementNS(SVG, 'svg');
  svg.setAttribute('class', cls);
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  const use = document.createElementNS(SVG, 'use');
  use.setAttribute('href', href);
  svg.append(use);
  return svg;
}
export const icon = name => sprite(`/icons.svg#${name}`, 'icon');

// ---- Text ----

export const plural = (n, word) => `${n.toLocaleString()} ${word}${n === 1 ? '' : 's'}`;

export function size(n) {
  if (n < 1024) return plural(n, 'byte');
  const [value, unit] = n < 1024 * 1024 ? [n / 1024, 'KiB'] : [n / 1024 / 1024, 'MiB'];
  return `${value.toLocaleString(undefined, { maximumFractionDigits: 1 })} ${unit}`;
}

export const when = at => new Date(at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });

const RELATIVE = new Intl.RelativeTimeFormat('en', { numeric: 'auto' });
// time shows how long ago or how soon, with the exact time as a tooltip.
export function time(at) {
  const seconds = (new Date(at) - Date.now()) / 1000;
  const [unit, length] = [['day', 86400], ['hour', 3600], ['minute', 60]].find(([, l]) => Math.abs(seconds) >= l) ?? ['minute', 60];
  return h('time', { datetime: at, title: when(at) }, Math.abs(seconds) < 45 ? 'just now' : RELATIVE.format(Math.round(seconds / length), unit));
}

// ---- Buttons and small parts ----

// button takes an icon name, a text and the props of the element. Its handler
// may be async: the button is disabled meanwhile, and an error becomes a toast.
export function button(text, { icon: name, cls = '', onclick, label, ...props } = {}) {
  const node = h('button', {
    type: 'button', class: `btn ${cls}${text ? '' : ' icon-only'}`, 'aria-label': label, title: text ? null : label, ...props,
    onclick: onclick && (event => busy(node, () => onclick(event))),
  }, name && icon(name), text);
  return node;
}

export async function busy(node, work) {
  if (node.getAttribute('aria-disabled') === 'true') return;
  // aria-disabled keeps the focus, unlike disabled.
  const slow = setTimeout(() => node.setAttribute('aria-busy', 'true'), 150);
  node.setAttribute('aria-disabled', 'true');
  try { await work(); } catch (err) { oops(err); } finally {
    clearTimeout(slow);
    node.removeAttribute('aria-disabled');
    node.removeAttribute('aria-busy');
  }
}

export const linkButton = (text, href, { icon: name, cls = '', ...props } = {}) => h('a', { class: `btn ${cls}`, href, ...props }, name && icon(name), text);
export const outside = (text, href) => h('a', { href, target: '_blank', rel: 'noopener', class: 'link' }, text);

export function copyButton(text, label = 'Copy', props = {}) {
  const node = button(label, { icon: 'copy', cls: 'ghost', ...props, onclick: async () => {
    const value = typeof text === 'function' ? text() : text;
    try { await navigator.clipboard.writeText(value); } catch {
      return toast('The browser blocked copying. Select the text and copy it by hand.', true);
    }
    node.replaceChildren(icon('check'), 'Copied');
    setTimeout(() => node.replaceChildren(icon('copy'), label), 1600);
    props.oncopied?.();
  } });
  return node;
}

export const badge = (text, kind = '', name) => h('span', { class: `badge ${kind}` }, name && icon(name), text);

export const panel = (title, { aside, note, body, footer, cls = '', id } = {}, ...children) => h('section', { class: `panel ${cls}`, id },
  title && h('header', {}, h('div', {}, h('h2', {}, title), note && h('small', {}, note)), aside),
  body === false ? children : children.length > 0 && h('div', { class: 'body' }, children),
  footer && h('footer', {}, footer));

export const callout = (text, kind = '', name = kind ? 'triangle-alert' : 'info', ...more) =>
  h('div', { class: `callout ${kind}` }, icon(name), h('div', {}, text), more);

export const empty = (name, title, text, ...actions) => h('div', { class: 'empty' }, icon(name), h('h2', {}, title), h('p', {}, text),
  actions.length > 0 && h('div', { class: 'row' }, actions));

export const field = (label, input, hint) => h('label', { class: 'field' }, label, input, hint && h('small', {}, hint));

export function segments(label, name, options, value, onchange) {
  return h('div', { class: 'segments', role: 'radiogroup', 'aria-label': label }, options.map(([key, text, iconName]) =>
    h('label', {}, h('input', { type: 'radio', name, value: key, checked: String(key) === String(value), onchange: () => onchange(key) }), iconName && icon(iconName), text)));
}

// tabs shows one of several things. Arrow keys move between them.
export function tabs(label, items, first, onchange) {
  const show = key => {
    list.querySelectorAll('button').forEach(b => {
      b.setAttribute('aria-selected', b.dataset.key === key);
      b.tabIndex = b.dataset.key === key ? 0 : -1;
    });
    onchange(key);
  };
  const list = h('div', { class: 'tabs', role: 'tablist', 'aria-label': label, onkeydown: event => {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[event.key];
    if (!step) return;
    const all = [...list.children];
    const next = all[(all.indexOf(document.activeElement) + step + all.length) % all.length];
    next.focus();
    show(next.dataset.key);
  } }, items.map(([key, text]) => h('button', { type: 'button', role: 'tab', 'data-key': key, onclick: () => show(key) }, text)));
  show(first);
  return list;
}

// ---- Toasts, dialogs, menus ----

export function toast(text, isError = false) {
  const area = document.getElementById('toasts');
  const node = h('div', { class: `toast ${isError ? 'bad' : ''}`, role: isError ? 'alert' : 'status' },
    icon(isError ? 'triangle-alert' : 'circle-check'), h('p', {}, text), button('', { icon: 'x', cls: 'ghost', label: 'Dismiss', onclick: () => close() }));
  const close = () => { node.remove(); if (!area.childElementCount && area.matches(':popover-open')) area.hidePopover(); };
  if (area.matches(':popover-open')) area.hidePopover(); // to come above a dialog
  area.showPopover();
  area.append(node);
  for (const old of [...area.children].slice(0, -1)) if (old.textContent === node.textContent || area.childElementCount > 3) old.remove();
  setTimeout(close, isError ? 12000 : 5000);
  return close;
}

export const oops = err => { if (err.name !== 'AbortError') toast(err.message, true); };

// ask shows a dialog with a form. `act` does the work: while it runs the dialog
// stays, and an error is shown in it. The result is what act returned, or
// undefined after Cancel. Without a cancel button there is no way around it.
export function ask({ title, body, ok = 'OK', danger = false, cancel = 'Cancel', working = 'Working', act = () => {}, wide }) {
  return new Promise(resolve => {
    let result, running = false, finished = false;
    const error = h('p', { class: 'error', role: 'alert' });
    const go = h('button', { class: `btn ${danger ? 'danger solid' : 'primary'}` }, ok);
    const no = cancel && button(cancel, { onclick: () => dialog.close() });
    const form = h('form', { onsubmit: async event => {
      event.preventDefault();
      if (running) return;
      running = go.disabled = true;
      if (no) no.disabled = true;
      error.textContent = '';
      go.replaceChildren(icon('refresh-cw'), working);
      go.setAttribute('aria-busy', 'true');
      try {
        result = await act(new FormData(form)) ?? true;
        finished = true;
        dialog.close();
      } catch (err) {
        error.textContent = err.message;
      } finally {
        running = go.disabled = false;
        if (no) no.disabled = false;
        go.replaceChildren(ok);
        go.removeAttribute('aria-busy');
      }
    } }, h('h2', { id: 'dialog-title' }, title), body, error, h('div', { class: 'row end' }, no, go));
    const dialog = h('dialog', {
      'aria-labelledby': 'dialog-title', class: wide && 'wide',
      oncancel: event => { if (running || !cancel) event.preventDefault(); },
      onclose: () => {
        // Browsers close a dialog on the second Escape whatever the page says.
        if ((running || !cancel) && !finished) return dialog.showModal();
        dialog.remove();
        resolve(result);
      },
    }, form);
    document.body.append(dialog);
    dialog.showModal();
  });
}

// menu opens a list under a button. Items are [icon, text, action or href], a
// string for a heading, or null for a line.
export function menu(anchor, items) {
  if (anchor.getAttribute('aria-expanded') === 'true') return;
  const node = h('div', { class: 'menu', popover: 'auto', role: 'menu', onkeydown: event => {
    const all = [...node.querySelectorAll('.item')];
    const to = { ArrowDown: all.indexOf(document.activeElement) + 1, ArrowUp: all.indexOf(document.activeElement) - 1, Home: 0, End: -1 }[event.key];
    if (to === undefined) return;
    event.preventDefault();
    all.at(to % all.length).focus();
  }, ontoggle: event => {
    if (event.newState !== 'closed') return;
    anchor.setAttribute('aria-expanded', 'false');
    if (node.contains(document.activeElement) || document.activeElement === document.body) anchor.focus();
    node.remove();
  } }, items.filter(i => i !== false).map(item => {
    if (item === null) return h('hr');
    if (typeof item === 'string') return h('p', {}, item);
    const [name, text, action, note] = item;
    const inside = [icon(name), h('span', { class: 'grow' }, text), note && (typeof note === 'string' ? h('small', {}, note) : note)];
    return typeof action === 'string'
      ? h('a', { class: 'item', role: 'menuitem', href: action, onclick: () => node.hidePopover() }, inside)
      : h('button', { class: 'item', role: 'menuitem', type: 'button', onclick: () => { node.hidePopover(); action(); } }, inside);
  }));
  document.body.append(node);
  node.showPopover();
  const at = anchor.getBoundingClientRect(), box = node.getBoundingClientRect();
  node.style.minWidth = `${Math.max(210, at.width)}px`;
  node.style.left = `${Math.max(12, Math.min(at.left, innerWidth - Math.max(box.width, at.width) - 12))}px`;
  if (at.bottom + box.height + 12 > innerHeight && at.top > box.height) node.style.bottom = `${innerHeight - at.top + 6}px`;
  else node.style.top = `${at.bottom + 6}px`;
  anchor.setAttribute('aria-expanded', 'true');
  node.querySelector('.item')?.focus();
}

// ---- Preferences of this browser ----

const DEFAULTS = { theme: 'dark', board: 'slate', coordinates: true, side: 'white', speed: 700, editorSize: 13, rows: 100 };
export const prefs = { ...DEFAULTS };
try { Object.assign(prefs, JSON.parse(localStorage.getItem('chessdb'))); } catch { /* the defaults */ }

export function setPref(name, value) {
  prefs[name] = value;
  try { localStorage.setItem('chessdb', JSON.stringify(prefs)); } catch { toast('This browser does not keep settings, so this lasts until you close the page.', true); }
  dispatchEvent(new CustomEvent('prefs', { detail: prefs })); // theme.js paints it
}

export const themeItems = () => [['monitor', 'System', 'system'], ['sun', 'Light', 'light'], ['moon', 'Dark', 'dark']]
  .map(([name, text, key]) => [name, text, () => setPref('theme', key), prefs.theme === key && icon('check')]);

const themeIcon = () => icon(document.documentElement.dataset.theme === 'light' ? 'sun' : 'moon');
export const themeButton = () => {
  const node = button('', { cls: 'ghost', label: 'Theme', 'aria-haspopup': 'menu', onclick: () => menu(node, themeItems()) });
  node.replaceChildren(themeIcon());
  return node;
};
addEventListener('prefs', () => document.querySelector('[aria-label="Theme"]')?.replaceChildren(themeIcon()));

// search is a dialog over [icon, text, action, note, more words to find it by].
export function search(label, items) {
  if (document.querySelector('dialog')) return;
  let found = items, at = 0;
  const list = h('div', { role: 'listbox', id: 'found', 'aria-label': 'Results' });
  const run = item => { dialog.close(); Promise.resolve(item[2]()).catch(oops); };
  const mark = to => {
    at = (to + found.length) % found.length || 0;
    [...list.children].forEach((node, i) => node.setAttribute('aria-selected', i === at));
    list.children[at]?.scrollIntoView({ block: 'nearest' });
    input.setAttribute('aria-activedescendant', found.length ? `found-${at}` : '');
  };
  const draw = () => {
    const words = input.value.toLowerCase().split(/\s+/);
    const inside = text => words.every(w => text.toLowerCase().includes(w));
    const byName = items.filter(item => inside(`${item[1]} ${item[3] ?? ''}`));
    found = [...byName, ...items.filter(item => item[4] && !byName.includes(item) && inside(item[4]))];
    list.replaceChildren(...found.length ? found.map((item, i) => h('div', { class: 'item', role: 'option', id: `found-${i}`, onclick: () => run(item), onpointermove: () => at !== i && mark(i) },
      icon(item[0]), h('span', { class: 'grow' }, item[1]), item[3] && h('small', {}, item[3]))) : [h('p', { class: 'muted' }, 'Nothing found.')]);
    if (found.length) mark(0);
  };
  const input = h('input', { role: 'combobox', 'aria-expanded': 'true', 'aria-controls': 'found', 'aria-label': label, placeholder: label, autocomplete: 'off', spellcheck: 'false', autofocus: true, oninput: draw, onkeydown: event => {
    if (event.key === 'ArrowDown') mark(at + 1); else if (event.key === 'ArrowUp') mark(at - 1); else if (event.key === 'Enter' && found.length) run(found[at]); else return;
    event.preventDefault();
  } });
  const dialog = h('dialog', { class: 'palette', 'aria-label': 'Search', onclose: () => dialog.remove(), onclick: event => { if (event.target === dialog) dialog.close(); } }, h('div', { class: 'query' }, icon('search'), input, h('kbd', {}, 'Esc')), list);
  draw();
  document.body.append(dialog);
  dialog.showModal();
}

export const finder = (label, onclick) => h('button', { type: 'button', class: 'finder', 'aria-label': label, onclick }, icon('search'), h('span', {}, 'Search'), h('kbd', {}, 'Ctrl K'));
export const onSearchKey = open => addEventListener('keydown', event => {
  if (event.key.toLowerCase() !== 'k' || !(event.ctrlKey || event.metaKey)) return;
  event.preventDefault();
  open();
});

// ---- Server ----

// Integers past 2^53 would lose digits, so they stay as text.
const exact = (_, value, context) =>
  Number.isInteger(value) && !Number.isSafeInteger(value) && context?.source ? context.source : value;

function failure(status, answer) {
  const err = new Error((answer?.error ?? `the server answered with status ${status}`).replace(/^./, c => c.toUpperCase()) +
    (answer?.retryAt ? `. Try again after ${when(answer.retryAt)}` : '') + '.');
  return Object.assign(err, { status, code: answer?.code });
}
const UNREACHABLE = 'Could not reach the server. Check that it is running and try again.';

// api talks to the server. What is sent is JSON, or bytes from a Blob.
export async function api(method, path, body, signal) {
  const isBytes = body instanceof Blob;
  let res;
  try {
    res = await fetch('/v1/' + path, {
      method, signal, redirect: 'error',
      body: body === undefined || isBytes ? body : JSON.stringify(body),
      headers: body === undefined ? {} : { 'Content-Type': isBytes ? body.type || 'application/octet-stream' : 'application/json' },
    });
  } catch (err) {
    if (signal?.aborted) throw err;
    throw new Error(UNREACHABLE);
  }
  if (res.ok) return res;
  throw failure(res.status, await res.json().catch(() => null));
}

export const json = async (...args) => JSON.parse(await (await api(...args)).text(), exact);

// send uploads a file and reports how much of it has left, which fetch cannot.
export const send = (path, file, progress) => new Promise((resolve, reject) => {
  const req = new XMLHttpRequest();
  req.open('PUT', '/v1/' + path);
  req.setRequestHeader('Content-Type', file.type || 'application/octet-stream');
  req.upload.onprogress = event => progress(event.loaded / event.total);
  req.onerror = () => reject(new Error(UNREACHABLE));
  req.onload = () => {
    let answer = null;
    try { answer = JSON.parse(req.responseText); } catch { /* no details */ }
    if (req.status < 300) resolve(answer); else reject(failure(req.status, answer));
  };
  req.send(file);
});

export function save(blob, name) {
  const url = URL.createObjectURL(blob);
  h('a', { href: url, download: name }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

export const download = async (path, name) => save(await (await api('GET', path)).blob(), name);
