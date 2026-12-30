// Small helpers that every view uses.

// h makes an element. Text is always set as text, never as HTML.
export function h(tag, props, ...children) {
  const node = document.createElement(tag);
  for (const [name, value] of Object.entries(props ?? {})) {
    if (name.startsWith('on')) node.addEventListener(name.slice(2), value);
    else if (value === true) node.setAttribute(name, '');
    else if (value !== false && value != null) node.setAttribute(name, value);
  }
  node.append(...children.flat().filter(c => c != null && c !== false));
  return node;
}

export const plural = (n, word) => `${n.toLocaleString()} ${word}${n === 1 ? '' : 's'}`;

export function size(n) {
  if (n < 1024) return plural(n, 'byte');
  const [value, unit] = n < 1024 * 1024 ? [n / 1024, 'KiB'] : [n / 1024 / 1024, 'MiB'];
  return `${value.toLocaleString(undefined, { maximumFractionDigits: 1 })} ${unit}`;
}

export const when = at => new Date(at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });

let hide;
export function say(text, isError = false) {
  const status = document.getElementById('status');
  clearTimeout(hide);
  status.textContent = text;
  status.className = isError ? 'shown error' : text ? 'shown' : '';
  if (text) hide = setTimeout(() => say(''), isError ? 12000 : 5000);
}

// Integers past 2^53 would lose digits, so they stay as text.
const exact = (_, value, context) =>
  Number.isInteger(value) && !Number.isSafeInteger(value) && context?.source ? context.source : value;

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
    throw new Error('Could not reach the server. Check that it is running and try again.');
  }
  if (res.ok) return res;
  const answer = await res.json().catch(() => ({}));
  const err = new Error((answer.error ?? `the server answered with status ${res.status}`).replace(/^./, c => c.toUpperCase()) +
    (answer.retryAt ? `. Try again after ${when(answer.retryAt)}` : '') + '.');
  err.status = res.status;
  throw err;
}

export const json = async (...args) => JSON.parse(await (await api(...args)).text(), exact);

export function save(blob, name) {
  const url = URL.createObjectURL(blob);
  h('a', { href: url, download: name }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

export async function download(path, name, button) {
  if (button) button.disabled = true;
  try {
    save(await (await api('GET', path)).blob(), name);
  } catch (err) {
    say(err.message, true);
  } finally {
    if (button) button.disabled = false;
  }
}

export async function copy(text) {
  try {
    await navigator.clipboard.writeText(text);
    say('Copied.');
  } catch {
    say('The browser blocked copying. Select the text and copy it by hand.', true);
  }
}

// ask shows a dialog with a form. `act` does the work: while it runs the dialog
// stays, and an error is shown in it. The result is what act returned, or
// undefined after Cancel.
export function ask({ title, body, ok = 'OK', danger = false, cancel = 'Cancel', busy = 'Working', act }) {
  return new Promise(resolve => {
    let result, working = false;
    const error = h('p', { class: 'error', role: 'alert' });
    const go = h('button', { class: danger ? 'danger' : 'primary' }, ok);
    const no = cancel && h('button', { type: 'button', onclick: () => dialog.close() }, cancel);
    const id = 'dialog-title';
    const form = h('form', { onsubmit: async event => {
      event.preventDefault();
      if (working) return;
      working = go.disabled = true;
      if (no) no.disabled = true;
      error.textContent = '';
      go.textContent = busy;
      try {
        result = await act(new FormData(form)) ?? true;
        dialog.close();
      } catch (err) {
        error.textContent = err.message;
      } finally {
        working = go.disabled = false;
        if (no) no.disabled = false;
        go.textContent = ok;
      }
    } }, h('h2', { id }, title), body, error, h('div', { class: 'row end' }, no, go));
    const dialog = h('dialog', {
      'aria-labelledby': id,
      oncancel: event => { if (working || !cancel) event.preventDefault(); },
      onclose: () => { dialog.remove(); resolve(result); },
    }, form);
    document.body.append(dialog);
    dialog.showModal();
  });
}

export const field = (label, input, hint) => h('label', { class: 'field' }, label, input, hint && h('small', {}, hint));
