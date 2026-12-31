// Runs before the first paint, so that the page never flashes in the wrong theme.
{
  let prefs = {};
  try { prefs = JSON.parse(localStorage.getItem('chessdb')) ?? {}; } catch { /* no storage, or not ours */ }
  const { classList, dataset } = document.documentElement;
  const system = matchMedia('(prefers-color-scheme: light)');
  const paint = () => {
    const light = prefs.theme === 'light' || (prefs.theme === 'system' && system.matches);
    dataset.theme = light ? 'light' : 'dark';
  };
  paint();
  system.addEventListener('change', paint);
  dataset.board = prefs.board ?? 'slate';
  classList.add('js');
  addEventListener('prefs', event => { prefs = event.detail; paint(); dataset.board = prefs.board; });
}
