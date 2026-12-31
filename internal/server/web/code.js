// Code with colours: blocks to copy, and the SQL editor.
import { copyButton, h, prefs, tabs } from './dom.js';

const words = text => `\\b(?:${text.replaceAll(' ', '|')})\\b`;
const SQL = 'ABORT ADD AFTER ALL ALTER ANALYZE AND AS ASC AUTOINCREMENT BEFORE BEGIN BETWEEN BLOB BY CASCADE CASE CAST CHECK COLLATE COLUMN COMMIT CONFLICT CONSTRAINT CREATE CROSS CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP DEFAULT DELETE DESC DISTINCT DO DROP EACH ELSE END ESCAPE EXCEPT EXISTS EXPLAIN FILTER FOR FOREIGN FROM FULL GENERATED GLOB GROUP HAVING IF IGNORE IN INDEX INNER INSERT INSTEAD INTEGER INTERSECT INTO IS ISNULL JOIN KEY LEFT LIKE LIMIT NATURAL NOT NOTNULL NULL NULLS NUMERIC OFFSET ON OR ORDER OUTER OVER PARTITION PRAGMA PRIMARY REAL RECURSIVE REFERENCES REPLACE RETURNING RIGHT ROLLBACK ROW ROWID ROWS SELECT SET STRICT TABLE TEMP TEXT THEN TO TRIGGER UNION UNIQUE UPDATE USING VALUES VIEW VIRTUAL WHEN WHERE WINDOW WITH WITHOUT';
const JS = 'async await catch const else export finally for from function if import let new of return throw try';
const PY = 'and as assert def elif else except finally for from if import in is lambda not or raise return try while with None True False';
const GO = 'break case const continue defer else for func go if import interface map nil package range return select struct switch type var';
const SH = 'curl export cat echo';

const rule = (comment, string, keys, flags = '') => new RegExp(`(?<c>${comment})|(?<s>${string})|(?<n>\\b\\d[\\w.]*\\b)|(?<k>${words(keys)})`, 'g' + flags);
const DOUBLE = '"(?:[^"\\\\\\n]|\\\\.)*"?', SINGLE = "'(?:[^'\\\\\\n]|\\\\.)*'?";
const RULES = {
  sql: rule('--[^\\n]*|/\\*[\\s\\S]*?(?:\\*/|$)', "'(?:[^']|'')*'?|\"[^\"]*\"?", SQL, 'i'),
  javascript: rule('//[^\\n]*', `${DOUBLE}|${SINGLE}|\`[^\`]*\`?`, JS),
  python: rule('#[^\\n]*', `${DOUBLE}|${SINGLE}`, PY),
  go: rule('//[^\\n]*', `${DOUBLE}|\`[^\`]*\`?`, GO),
  bash: rule('(?<=^|\\s)#[^\\n]*', `${DOUBLE}|'[^']*'?`, SH),
  json: rule('(?!)', DOUBLE, 'true false null'),
};

export function highlight(text, language) {
  const out = [];
  let at = 0;
  for (const m of RULES[language] ? text.matchAll(RULES[language]) : []) {
    if (m.index > at) out.push(text.slice(at, m.index));
    const kind = Object.keys(m.groups).find(k => m.groups[k] !== undefined);
    out.push(h('span', { class: `t-${kind}` }, m[0]));
    at = m.index + m[0].length;
  }
  out.push(text.slice(at));
  return out;
}

// codeBlock shows [[language, name, text], ...] with a tab for each. onpick hears
// which one the reader chose.
export function codeBlock(label, examples, first = examples[0][1], onpick) {
  const pre = h('pre', { tabindex: 0, 'aria-label': label });
  let current;
  const show = name => {
    if (current && name !== current[1]) onpick?.(name);
    current = examples.find(e => e[1] === name);
    pre.replaceChildren(...highlight(current[2], current[0]));
    pre.scrollLeft = 0;
  };
  const head = examples.length > 1 ? tabs(label, examples.map(e => [e[1], e[1]]), first, show) : h('span', { class: 'label' }, label);
  if (examples.length === 1) show(examples[0][1]);
  return h('div', { class: 'code' }, h('header', {}, head, copyButton(() => current[2])), pre);
}

// sqlEditor is a text area over its own text in colours. The box around both
// scrolls, so they cannot drift apart.
export function sqlEditor({ value, onrun, oninput }) {
  const back = h('pre', { 'aria-hidden': 'true' });
  const lines = h('div', { class: 'gutter', 'aria-hidden': 'true' });
  const paint = () => {
    back.replaceChildren(...highlight(area.value, 'sql'), '\n');
    lines.textContent = Array.from({ length: area.value.split('\n').length }, (_, i) => i + 1).join('\n');
  };
  const area = h('textarea', { spellcheck: 'false', autocapitalize: 'off', autocomplete: 'off', wrap: 'off', 'aria-label': 'SQL', placeholder: 'SELECT ...',
    oninput: () => { paint(); oninput(area.value); },
    onkeydown: event => {
      if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) { event.preventDefault(); onrun(); }
    } });
  const node = h('div', { class: 'editor', onclick: event => { if (event.target !== area) area.focus(); } }, lines, h('div', { class: 'sheet' }, back, area));
  node.style.fontSize = `${prefs.editorSize}px`;
  const set = text => { area.value = text; paint(); oninput(text); };
  set(value);
  return { node, area, set, selected: () => area.value.slice(area.selectionStart, area.selectionEnd) };
}
