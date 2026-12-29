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
})();
