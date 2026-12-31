// The API documentation works as plain HTML. This adds tabs, colours, copy
// buttons, search and links to each part.
import { button, finder, h, icon, onSearchKey, prefs, search, setPref, themeButton } from './dom.js';
import { codeBlock } from './code.js';

const LOCAL = 'http://127.0.0.1:8347'; // the address in the examples
const main = document.getElementById('content'), contents = document.getElementById('contents');
const sections = [...main.querySelectorAll('section')];

for (const code of main.querySelectorAll('[data-base]')) code.textContent = code.textContent.replace(LOCAL, location.origin);

const groups = [...main.querySelectorAll('.examples')].map(node => ({
  node, label: node.dataset.label,
  list: [...node.children].map(pre => [pre.dataset.lang, pre.dataset.name, pre.textContent.replaceAll(LOCAL, location.origin)]),
}));
// All examples show the language that the reader picked in one of them.
function draw(name, picked) {
  const top = picked?.node.getBoundingClientRect().top;
  for (const group of groups) {
    if (picked && group.list.length < 2) continue;
    group.node.replaceChildren(codeBlock(group.label, group.list, group.list.some(e => e[1] === name) ? name : undefined, choice => {
      setPref('language', choice);
      draw(choice, group);
    }));
  }
  if (!picked) return;
  scrollBy({ top: picked.node.getBoundingClientRect().top - top, behavior: 'instant' });
  picked.node.querySelector('[aria-selected="true"]').focus({ preventScroll: true });
}
draw(prefs.language);

const show = id => { location.hash = id; };
const names = new Map(sections.map(section => [section, section.querySelector('h2').textContent]));
for (const [section, name] of names) section.querySelector('h2').append(h('a', { class: 'anchor', href: `#${section.id}`, 'aria-label': `Link to ${name}` }, icon('link')));

const words = new Map(sections.map(s => [s, s.textContent]));
const find = () => search('Search the documentation', sections.map(s =>
  [s.querySelector('.route') ? 'square-terminal' : 'hash', names.get(s), () => show(s.id), s.querySelector('.route code')?.textContent, words.get(s)]));
onSearchKey(find);
document.getElementById('tools').prepend(finder('Search the documentation', find));
document.getElementById('tools').append(themeButton());

contents.popover = 'auto';
contents.addEventListener('click', event => { if (event.target.closest('a') && contents.matches(':popover-open')) contents.hidePopover(); });
document.querySelector('.masthead > div').prepend(button('', { icon: 'menu', cls: 'ghost burger', label: 'Contents', popovertarget: 'contents' }));

// The contents mark the part under the masthead.
let current;
function mark() {
  const at = innerHeight + scrollY >= document.documentElement.scrollHeight - 2 ? sections.at(-1) : sections.findLast(s => s.getBoundingClientRect().top < 140) ?? sections[0];
  if (at === current) return;
  current = at;
  for (const a of contents.querySelectorAll('a')) {
    if (a.hash === `#${at.id}`) { a.setAttribute('aria-current', 'true'); if (!contents.matches(':hover')) contents.scrollTo({ top: a.offsetTop - contents.clientHeight / 2 }); } else a.removeAttribute('aria-current');
  }
}
addEventListener('scroll', mark, { passive: true });
mark();
// The examples changed the height of the page above the part in the address.
if (location.hash) document.getElementById(location.hash.slice(1))?.scrollIntoView();
