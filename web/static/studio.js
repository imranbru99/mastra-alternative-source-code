(() => {
  const $ = (s, r = document) => r.querySelector(s), $$ = (s, r = document) => [...r.querySelectorAll(s)];
  const box = $('[data-live]');
  let typed = false, again = null, busy = false;
  document.addEventListener('input', e => { if (e.target.closest('[data-live]')) typed = true; });
  const load = async () => {
    // never take away what somebody is typing
    if (busy || typed || $('dialog[open]')) return;
    busy = true;
    try {
      const r = await fetch(location.href, {headers: {'X-Live': '1'}}), t = await r.text();
      const d = new DOMParser().parseFromString(t, 'text/html').querySelector('[data-live]');
      if (r.ok && d && !typed && !getSelection().toString()) {
        if (d.dataset.goto) { location.href = d.dataset.goto; return; }
        if (r.redirected && new URL(r.url).pathname !== location.pathname) { location.href = r.url; return; }
        const open = new Set($$('details[open][id]', box).map(x => x.id)), side = $$('.scroller', box).map(x => x.scrollLeft);
        box.innerHTML = d.innerHTML;
        $$('details[id]', box).forEach(x => { if (open.has(x.id)) x.open = true; });
        $$('.scroller', box).forEach((x, i) => x.scrollLeft = side[i] || 0);
      }
    } catch { /* the next event tries again */ }
    busy = false;
  };
  if (box && window.live) {
    const id = box.dataset.live;
    live.addEventListener('moved', e => {
      const run = String(JSON.parse(e.data).run);
      if (id !== 'all' && run !== id && run !== '0') return;
      clearTimeout(again); again = setTimeout(load, 350);
    });
    if (box.dataset.every) setInterval(load, box.dataset.every * 1000);
  }
  document.addEventListener('click', e => {
    const c = e.target.closest('[data-copy]');
    if (c) navigator.clipboard?.writeText($(c.dataset.copy).textContent).then(() => { c.textContent = 'Copied'; });
  });
})();
