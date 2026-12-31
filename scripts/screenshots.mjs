// Takes the screenshots in docs/screenshots: runs Spomory against the real
// Spotify catalogue, but with a made-up account, history and Liked Songs. No
// real account is read or changed; only catalogue reads go to Spotify.
//
//   npm install --no-save playwright && npx playwright install chromium
//   SPOTIFY_CLIENT_ID=... SPOTIFY_CLIENT_SECRET=... node scripts/screenshots.mjs
//
// The episodes are pinned, so that a new run only shows what changed in the UI.
import { execFileSync, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import http from 'node:http';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { chromium } from 'playwright';

const HOUR = 3600e3, DAY = 24 * HOUR;
const SHOWS = [
  { name: 'A State of Trance', pattern: 'ASOT (?P<episode>\\d+)', artist: 'Armin van Buuren' },
  { name: 'Group Therapy', pattern: 'Group Therapy (?P<episode>\\d+)', artist: 'Above & Beyond' },
  { name: 'Future Sound of Egypt', pattern: 'FSOE (?P<episode>\\d+)', artist: 'Aly & Fila' },
];
// heard: first and last track played, ago: when the last one was. Episodes
// without them are new. done: marked as done by hand.
const EPISODES = [
  { id: '6eQVYFyIwJldbCZ6qCamNc', heard: [80, 91], ago: 16 * DAY, done: true }, // ASOT 1306
  { id: '3zZpqtn6NygwngmgpvhXdx', heard: [64, 75], ago: 9 * DAY, done: true }, // ASOT 1307
  { id: '4Tbtk5dKNBonA4YAq0L2FT', heard: [1, 42], ago: 2 * HOUR }, // ASOT 1308
  { id: '0Ll3bdN2hz2GUiqVhvhDeK' }, // ASOT 1309
  { id: '0BK084Dj34cdIw0MX82WMl', heard: [15, 26], ago: 13 * DAY }, // ABGT 706
  { id: '7J1NjaGwMxSxGZNavreF60', heard: [1, 15], ago: 4 * DAY }, // ABGT 707
  { id: '1DOeK7oxD7W0T4cdb4GPop' }, // ABGT 708
  { id: '2eArdpphpMTIkSxGUe0WGW', heard: [16, 28], ago: 12 * DAY }, // FSOE 992
  { id: '53gSILGHJYso0HOspmhV0z', heard: [1, 19], ago: 30 * HOUR }, // FSOE 993
  { id: '4i6kNHNzzJpVmTjFLqWzn8' }, // FSOE 994
  { id: '73WkY5UgSInHWUXj3bp5Ya' }, // FSOE 995
];
// The song of the first show's current episode to find the original of, and a
// search for the other version that is already in the Liked Songs.
const SONG = 'Everlasting';
const LIKED = { q: 'track:Everlasting artist:Armin van Buuren artist:SACHA', not: 'W&W' };

const root = path.resolve(import.meta.dirname, '..');
const out = path.join(root, 'docs/screenshots');

async function checked(res) {
  if (!res.ok) throw new Error(`${res.url.split('?')[0]}: HTTP ${res.status} ${await res.text()}`);
  return res;
}

async function catalogue() {
  const { SPOTIFY_CLIENT_ID: id, SPOTIFY_CLIENT_SECRET: secret } = process.env;
  if (!id || !secret) throw new Error('SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET must be set');
  const res = await checked(await fetch('https://accounts.spotify.com/api/token', {
    method: 'POST',
    headers: { Authorization: 'Basic ' + Buffer.from(`${id}:${secret}`).toString('base64') },
    body: new URLSearchParams({ grant_type: 'client_credentials' }),
  }));
  const { access_token: token } = await res.json();
  // An app token has no account to take the market from.
  return async (p, query = {}) => (await checked(await fetch(
    `https://api.spotify.com/v1${p}?${new URLSearchParams({ ...query, market: 'DE' })}`,
    { headers: { Authorization: `Bearer ${token}` } },
  ))).json();
}

// fakeAccount serves the made-up account and passes the rest on to `get`.
async function fakeAccount(get) {
  const now = Date.now();
  const albums = [];
  const history = [];
  for (const e of EPISODES) {
    const { tracks: _, ...album } = await get(`/albums/${e.id}`);
    albums.push(album);
    if (!e.heard) continue;
    const tracks = [];
    while (tracks.length < e.heard[1]) {
      const { items } = await get(`/albums/${e.id}/tracks`, { limit: 50, offset: tracks.length });
      if (!items.length) throw new Error(`${album.name} has only ${tracks.length} tracks`);
      tracks.push(...items);
    }
    for (let n = e.heard[0]; n <= e.heard[1]; n++) {
      history.push({ at: Math.round(now - e.ago - (e.heard[1] - n) * 200e3), track: { ...tracks[n - 1], album } });
    }
  }
  history.sort((a, b) => a.at - b.at);
  const found = await get('/search', { q: LIKED.q, type: 'track', limit: 10 });
  const liked = found.tracks.items.filter((t) => !t.name.includes(LIKED.not)).slice(0, 1);
  if (!liked.length) throw new Error('no track found for the Liked Songs');

  async function answer(req, url) {
    const q = Object.fromEntries(url.searchParams);
    const p = url.pathname.replace(/^\/v1/, '');
    if (p === '/api/token') return { access_token: 'fake', refresh_token: 'fake', expires_in: 3600, token_type: 'Bearer' };
    if (req.method !== 'GET') return null;
    if (p === '/me') return { id: 'demo', display_name: 'Demo', product: 'premium' };
    if (p === '/me/player/recently-played') {
      // Oldest first and less than a full page, so that repeated polls import
      // more than Spotify's 50 plays without Spomory seeing a gap.
      const items = history.filter((h) => h.at > Number(q.after || 0)).slice(0, 40);
      return {
        items: items.toReversed().map((h) => ({ track: h.track, played_at: new Date(h.at).toISOString() })),
        cursors: items.length ? { after: String(items.at(-1).at) } : null,
      };
    }
    if (p === '/me/tracks') {
      return { items: liked.slice(Number(q.offset || 0)).map((track) => ({ added_at: '2026-01-01T00:00:00Z', track })), total: liked.length };
    }
    if (p === '/me/library/contains') return q.uris.split(',').map((u) => liked.some((t) => t.uri === u));
    if (p.startsWith('/me')) return null;
    const artist = p.match(/^\/artists\/([^/]+)\/albums$/);
    if (artist) {
      const items = albums.filter((a) => a.artists.some((x) => x.id === artist[1]));
      const offset = Number(q.offset || 0);
      return { items: items.slice(offset, offset + Number(q.limit || 10)), total: items.length };
    }
    return get(p, q);
  }

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname === '/authorize') {
      const back = new URL(url.searchParams.get('redirect_uri'));
      back.search = new URLSearchParams({ code: 'fake', state: url.searchParams.get('state') });
      res.writeHead(302, { Location: back.href }).end();
      return;
    }
    let status = 200, body;
    try {
      body = await answer(req, url);
      if (body === null) [status, body] = [404, { error: { status: 404, message: 'not faked' } }];
    } catch (e) {
      console.error(e.message);
      [status, body] = [502, { error: { status: 502, message: 'catalogue request failed' } }];
    }
    res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body));
  });
  await new Promise((ok) => server.listen(0, '127.0.0.1', ok));
  return { server, polls: Math.ceil(history.length / 40) };
}

async function freePort() {
  const s = http.createServer();
  await new Promise((ok) => s.listen(0, '127.0.0.1', ok));
  const { port } = s.address();
  await new Promise((ok) => s.close(ok));
  return port;
}

async function waitFor(what, check) {
  for (let i = 0; i < 100; i++) {
    if (await check()) return;
    await new Promise((ok) => setTimeout(ok, 200));
  }
  throw new Error(`timed out waiting for ${what}`);
}

async function shoot(page, name, height) {
  const broken = await page.evaluate(async () => {
    const images = [...document.images];
    for (const i of images) i.loading = 'eager';
    await Promise.all(images.map((i) => i.decode().catch(() => {})));
    return images.filter((i) => !i.naturalWidth).map((i) => i.src);
  });
  if (broken.length) throw new Error(`${name}: images did not load: ${broken}`);
  if (height) await page.setViewportSize({ width: page.viewportSize().width, height });
  await page.waitForTimeout(400); // transitions
  // Playwright writes no WebP, but the browser can convert to it.
  const png = (await page.screenshot()).toString('base64');
  const blank = await page.context().newPage();
  const data = await blank.evaluate(async (src) => {
    const img = new Image();
    img.src = src;
    await img.decode();
    const canvas = document.createElement('canvas');
    [canvas.width, canvas.height] = [img.naturalWidth, img.naturalHeight];
    canvas.getContext('2d').drawImage(img, 0, 0);
    return canvas.toDataURL('image/webp', 0.88).split(',')[1];
  }, `data:image/png;base64,${png}`);
  await blank.close();
  writeFileSync(path.join(out, `${name}.webp`), Buffer.from(data, 'base64'));
  console.log(`docs/screenshots/${name}.webp`);
}

async function screenshots(browser, base, polls) {
  const look = { deviceScaleFactor: 2, colorScheme: 'dark', locale: 'en-GB' };
  const desktop = await browser.newContext({ ...look, viewport: { width: 1200, height: 800 } });
  const page = await desktop.newPage();
  const post = async (url, form) => {
    const res = await desktop.request.post(base + url, { form: { back: '/', ...form }, headers: { Origin: base } });
    if (!res.ok()) throw new Error(`POST ${url}: HTTP ${res.status()}`);
  };

  await page.goto(`${base}/auth/login`);
  for (const s of SHOWS) await post('/shows', { name: s.name, title_pattern: s.pattern, artist_filter: s.artist });
  for (let i = 0; i < polls; i++) await post('/poll');
  await post('/discover');
  // Discovery goes on in the background.
  const fresh = EPISODES.filter((e) => !e.heard).length;
  await waitFor('the new episodes', async () => {
    await page.goto(base);
    return await page.locator('.unheard .badge').count() === fresh;
  });
  const show = await page.locator('.card', { hasText: SHOWS[0].name }).getByText('All episodes').getAttribute('href');
  for (const e of EPISODES.filter((e) => e.done)) await post(`${show}/episodes/${e.id}/done`, { done: '1' });

  await page.goto(base);
  const songs = await page.locator('.card', { hasText: SHOWS[0].name }).locator('a.art').getAttribute('href');
  await shoot(page, 'overview', await page.evaluate(() => Math.ceil(document.querySelector('.cards').getBoundingClientRect().bottom) + 24));

  await page.setViewportSize({ width: 900, height: 760 });
  await page.goto(base + show);
  await shoot(page, 'show');

  await page.goto(base + songs);
  const song = page.locator('li.song', { hasText: SONG }).first();
  await song.locator('[data-original]').click();
  await song.locator('.matches').first().waitFor();
  await page.mouse.move(2, 2); // no hover styles
  await song.evaluate((li) => {
    document.activeElement.blur();
    const top = li.previousElementSibling.getBoundingClientRect().top + scrollY;
    scrollTo(0, top - document.querySelector('header').offsetHeight);
  });
  await shoot(page, 'original');

  const phone = await browser.newContext({
    ...look, viewport: { width: 390, height: 844 }, isMobile: true, storageState: await desktop.storageState(),
  });
  const mobile = await phone.newPage();
  await mobile.goto(base);
  await shoot(mobile, 'mobile');
}

const tmp = mkdtempSync(path.join(tmpdir(), 'spomory-screenshots-'));
let fake, app, browser;
try {
  mkdirSync(out, { recursive: true });
  const binary = path.join(tmp, 'spomory');
  execFileSync('go', ['build', '-o', binary, './cmd/spomory'], { cwd: root, stdio: 'inherit' });
  fake = await fakeAccount(await catalogue());
  const spotify = `http://127.0.0.1:${fake.server.address().port}`;
  const addr = `127.0.0.1:${await freePort()}`;
  const base = `http://${addr}`;
  app = spawn(binary, {
    cwd: tmp,
    stdio: ['ignore', 'ignore', 'inherit'],
    env: {
      PATH: process.env.PATH, SPOTIFY_CLIENT_ID: 'fake', BASE_URL: base, LISTEN_ADDR: addr,
      ENCRYPTION_KEY: randomBytes(32).toString('hex'), DATA_DIR: path.join(tmp, 'data'),
      SPOTIFY_ACCOUNTS_URL: spotify, SPOTIFY_API_URL: `${spotify}/v1`,
    },
  });
  await waitFor('Spomory to start', async () => {
    if (app.exitCode !== null) throw new Error('Spomory did not start');
    return fetch(`${base}/healthz`).then((r) => r.ok, () => false);
  });
  browser = await chromium.launch();
  await screenshots(browser, base, fake.polls);
} finally {
  await browser?.close();
  if (app && app.exitCode === null) {
    const gone = new Promise((ok) => app.once('exit', ok));
    app.kill();
    await gone;
  }
  fake?.server.close();
  fake?.server.closeAllConnections();
  rmSync(tmp, { recursive: true, force: true });
}
