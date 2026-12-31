// Play now: PUT /me/player/play through the server. Without an active
// device the server answers 409 with the device list; offer a picker.
(function () {
  const dialog = document.getElementById('devices');
  const list = document.getElementById('device-list');

  async function play(album, track, device, btn) {
    btn.setAttribute('aria-busy', 'true');
    let res;
    try {
      res = await fetch('/play/' + encodeURIComponent(album), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ track_id: track, device_id: device || '' }),
      });
    } catch (e) {
      btn.removeAttribute('aria-busy');
      alert('Network error: ' + e);
      return;
    }
    btn.removeAttribute('aria-busy');
    if (res.status === 409) {
      const data = await res.json();
      list.innerHTML = '';
      if (!data.devices || !data.devices.length) {
        list.innerHTML = '<p class="muted">Spotify reports no devices. Open the Spotify app on your phone or computer, then try again.</p>';
      }
      for (const d of data.devices || []) {
        const b = document.createElement('button');
        b.textContent = d.name + ' (' + d.type + ')';
        b.onclick = () => { dialog.close(); play(album, track, d.id, btn); };
        list.appendChild(b);
      }
      dialog.showModal();
      return;
    }
    if (!res.ok) {
      let msg = 'HTTP ' + res.status;
      try { msg = (await res.json()).error || msg; } catch (_) {}
      alert('Could not start playback: ' + msg);
      return;
    }
    const old = btn.textContent;
    btn.textContent = 'Playing';
    setTimeout(() => { btn.textContent = old; }, 4000);
  }

  document.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-play]');
    if (!btn) return;
    e.preventDefault();
    play(btn.dataset.album, btn.dataset.track, null, btn);
  });

  // Find original: the server answers with the matches as an HTML fragment.
  // A second click closes them again. Reopening asks anew, as the user may have
  // changed their library in Spotify meanwhile.
  async function findOriginal(btn) {
    const box = document.getElementById(btn.getAttribute('aria-controls'));
    const show = (open) => {
      box.hidden = !open;
      btn.setAttribute('aria-expanded', String(open));
      btn.textContent = open ? 'Close' : 'Find original';
    };
    if (!box.hidden) { show(false); return; }
    btn.setAttribute('aria-busy', 'true');
    try {
      const res = await fetch(btn.dataset.original);
      if (res.status === 401) { location.href = '/'; return; }
      if ((res.headers.get('Content-Type') || '').startsWith('text/html')) {
        box.innerHTML = await res.text();
      } else {
        box.textContent = 'Something went wrong (HTTP ' + res.status + ').';
      }
    } catch (e) {
      box.textContent = 'Network error: ' + e;
    } finally {
      btn.removeAttribute('aria-busy');
    }
    show(true);
  }

  async function save(btn) {
    btn.setAttribute('aria-busy', 'true');
    let msg = '';
    try {
      const res = await fetch('/library/' + encodeURIComponent(btn.dataset.save), { method: 'POST' });
      if (!res.ok) {
        msg = 'HTTP ' + res.status;
        try { msg = (await res.json()).error || msg; } catch (_) {}
      }
    } catch (e) {
      msg = 'Network error: ' + e;
    }
    btn.removeAttribute('aria-busy');
    if (msg) { alert('Could not save the song: ' + msg); return; }
    btn.textContent = 'Saved';
    btn.className = 'ghost';
    btn.disabled = true;
  }

  document.addEventListener('click', (e) => {
    const find = e.target.closest('[data-original]');
    if (find) findOriginal(find);
    const saveBtn = e.target.closest('[data-save]');
    if (saveBtn) save(saveBtn);
  });

  // The Content-Security-Policy allows no inline handlers, so the small
  // behaviours live here: data-close closes a dialog, data-confirm asks
  // before a button or form goes through.
  document.addEventListener('click', (e) => {
    const closer = e.target.closest('[data-close]');
    if (closer) {
      document.getElementById(closer.dataset.close).close();
      return;
    }
    const btn = e.target.closest('button[data-confirm]');
    if (btn && !confirm(btn.dataset.confirm)) e.preventDefault();
  });
  document.addEventListener('submit', (e) => {
    const form = e.target.closest('form[data-confirm]');
    if (form && !confirm(form.dataset.confirm)) e.preventDefault();
  });

  // Reload a visible page as often as the server polls Spotify for a user
  // listening to a show, so that it shows the current progress, and at once after coming back
  // to it after a while. Only signed-in pages have anything to refresh.
  const RELOAD_EVERY = Number(document.body.dataset.reloadSeconds) * 1000;
  const STALE_AFTER = 60 * 1000;
  let freshAt = Date.now();
  let hiddenAt = null;
  let stale = false;
  let checking = false;

  // A reload must not throw away typed input or found originals, collapse what
  // the user opened, or close the device picker.
  function busy() {
    return dialog.open || document.activeElement.matches('input') ||
      document.querySelector('[aria-busy=true], .original:not([hidden]), details[open]') !== null ||
      [...document.querySelectorAll('input:not([type=hidden])')].some((i) => i.value !== i.defaultValue);
  }

  function due() {
    return (stale || Date.now() - freshAt >= RELOAD_EVERY) && !document.hidden && !busy();
  }

  // A phone that just woke up may not be online yet. Reloading then would
  // replace the page with a browser error, so ask the server first.
  async function refresh() {
    if (checking || !due()) return;
    checking = true;
    let ok = false;
    try {
      ok = (await fetch('/healthz', { cache: 'no-store', signal: AbortSignal.timeout(10000) })).ok;
    } catch (_) {}
    checking = false;
    if (ok && due()) location.reload();
  }

  function postpone() {
    freshAt = Date.now();
    stale = false;
  }

  if (RELOAD_EVERY) {
    // Checking every few seconds also catches up soon after the user is done
    // with what kept the page busy, or the server is reachable again.
    setInterval(refresh, 5000);
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) {
        hiddenAt = Date.now();
        return;
      }
      if (hiddenAt !== null && Date.now() - hiddenAt >= STALE_AFTER) stale = true;
      refresh();
    });
    // A reload would cancel a navigation that is still loading. Postpone
    // it instead of stopping, as a link may open the Spotify app and leave this
    // page open.
    window.addEventListener('beforeunload', postpone);
    document.addEventListener('submit', postpone);
  }
})();
